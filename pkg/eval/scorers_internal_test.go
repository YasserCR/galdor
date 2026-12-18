package eval

import "testing"

// Regression (audit low): the LLM-judge score parser must not read digits
// EMBEDDED in words (a model name like "gpt4", "v2"). With \b anchors those
// are ignored, so a reply that mentions them plus one real score parses to
// that score instead of refusing on a phantom conflict.
func TestParseJudgeScore_IgnoresEmbeddedDigits(t *testing.T) {
	t.Parallel()
	cases := []struct {
		raw    string
		wantN  int
		wantOK bool
	}{
		{"85", 85, true}, // bare integer
		{"Based on gpt4 analysis, score 85", 85, true}, // "gpt4" digit ignored
		{"v2 model answered; final 90", 90, true},      // "v2" digit ignored
		{"Option 2", 2, true},                          // standalone 2 is a real token
		{"matches 95 ... but only 70", 0, false},       // genuine conflict -> refuse
		{"no number here", 0, false},                   // nothing parseable
	}
	for _, c := range cases {
		n, ok := parseJudgeScore(c.raw)
		if ok != c.wantOK || (ok && n != c.wantN) {
			t.Errorf("parseJudgeScore(%q) = (%d, %v), want (%d, %v)", c.raw, n, ok, c.wantN, c.wantOK)
		}
	}
}

// A judge that reasons before it answers ends with the score on its own
// line. That line wins over every number the reasoning quotes; a last
// line that is a sentence leaves the reply to the older rules.
func TestParseJudgeScore_ScoreOnTheLastLine(t *testing.T) {
	t.Parallel()
	reasoned := "The report has all four sections. Its root cause matches the reference: " +
		"the v5.8.0 cache drives memory to 96% of its limit. The deploy is at 10:15 and memory " +
		"reaches its limit at 09:40 the next day, which is odd but minor."
	// noPercent quotes no "N%", so a reply built on it that has no score
	// line falls to the token rule, which refuses its mixed numbers.
	noPercent := "The v5.8.0 deploy at 10:15 matches the reference; memory peaks at 09:40."
	cases := []struct {
		name   string
		raw    string
		wantN  int
		wantOK bool
	}{
		{"bare score after reasoning", reasoned + "\n\n95", 95, true},
		{"score label", reasoned + "\nScore: 88", 88, true},
		{"final score label", reasoned + "\n\nFinal score: 72", 72, true},
		{"out of 100", reasoned + "\n\n**90/100**", 90, true},
		{"percent", reasoned + "\n91%", 91, true},
		{"emphasis and period", reasoned + "\n\n**93**.", 93, true},
		{"emphasis on the label", reasoned + "\n\n**Score:** 92", 92, true},
		{"heading and code", reasoned + "\n## Final score: `85`", 85, true},
		{"zero", "The root cause disagrees with the reference.\n\n0", 0, true},
		{"over 100 clamps", reasoned + "\n\n120", 100, true},
		{"trailing blank lines", reasoned + "\n\n95\n\n", 95, true},
		{"last line is a sentence", noPercent + "\nI would give it 95 but the 09:40 time is odd.", 0, false},
		{"number glued to words", noPercent + "\nv95", 0, false},
		{"four digits", noPercent + "\n\n1015", 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			n, ok := parseJudgeScore(c.raw)
			if ok != c.wantOK || (ok && n != c.wantN) {
				t.Errorf("parseJudgeScore(...%q) = (%d, %v), want (%d, %v)", tail(c.raw), n, ok, c.wantN, c.wantOK)
			}
		})
	}
}

func tail(s string) string {
	if len(s) > 40 {
		return s[len(s)-40:]
	}
	return s
}

// A percentage quoted in the reasoning is not a score. One counts only
// after a score label or on a last line of its own; the token rule
// leaves percentages out, so the score is read from the other numbers
// or the reply fails to parse.
func TestParseJudgeScore_QuotedPercentIsNotAScore(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		raw    string
		wantN  int
		wantOK bool
	}{
		{"quoted percent, score mid-reply", "Memory sits at 96% of its limit. Score: 95 because the cause matches.", 95, true},
		{"quoted percent beside out-of-100", "Memory sits at 96% of its limit. I rate it 90/100 overall, a strong match.", 90, true},
		{"labeled percent beside quoted percent", "The 5xx rate was 12% before the fix. Score: 85% for the report.", 85, true},
		{"rating of", "With memory at 97% the cause is clear; rating of 80% for the report.", 80, true},
		{"labeled lone percent", "I'd give it 72%", 72, true},
		{"percent on its own last line", "Strong answer.\n72%", 72, true},
		{"unlabeled lone percent is not a score", "Strong answer, memory at 96% is explained.", 0, false},
		{"unlabeled percent beside a score token", "Memory at 96% is explained; 90 overall.", 90, true},
		{"two labeled percents disagree", "Score: 70% at first, then Score: 90% after a second read.", 0, false},
		{"out-of-100 forms disagree", "First 60/100, then 80/100.", 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			n, ok := parseJudgeScore(c.raw)
			if ok != c.wantOK || (ok && n != c.wantN) {
				t.Errorf("parseJudgeScore(%q) = (%d, %v), want (%d, %v)", c.raw, n, ok, c.wantN, c.wantOK)
			}
		})
	}
}
