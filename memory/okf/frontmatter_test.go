package okf

import "testing"

func TestParseFrontmatter(t *testing.T) {
	cases := []struct {
		name     string
		text     string
		state    fmState
		body     string
		bodyLine int
	}{
		{"basic", "---\ntype: Metric\n---\nhello\nworld", fmOK, "hello\nworld", 4},
		{"crlf", "---\r\ntype: Metric\r\n---\r\nbody", fmOK, "body", 4},
		{"bom", "\ufeff---\ntype: Metric\n---\nbody", fmOK, "body", 4},
		{"empty block", "---\n---\nbody", fmOK, "body", 3},
		{"no trailing newline", "---\ntype: A\n---", fmOK, "", 4},
		{"absent", "# Title\nbody", fmAbsent, "# Title\nbody", 1},
		// The delimiter must be exactly ---.
		{"indented delimiter", " ---\ntype: A\n---\n", fmAbsent, " ---\ntype: A\n---\n", 1},
		{"unterminated", "---\ntype: A\nbody", fmInvalid, "", 4},
		{"not a mapping", "---\n- a\n- b\n---\n", fmInvalid, "", 5},
		{"bad yaml", "---\ntype: [a\n---\n", fmInvalid, "", 4},
		{"duplicate", "---\ntype: A\ntype: B\n---\n", fmDuplicate, "", 5},
		{"nested duplicate", "---\ntype: A\ngenerated: { by: x/1, by: y/2 }\n---\n", fmDuplicate, "", 5},
	}
	for _, c := range cases {
		fm := parseFrontmatter(c.text)
		if fm.state != c.state {
			t.Errorf("%s: state = %v, want %v (%s)", c.name, fm.state, c.state, fm.problem)
			continue
		}
		if c.state == fmOK || c.state == fmAbsent {
			if fm.body != c.body {
				t.Errorf("%s: body = %q, want %q", c.name, fm.body, c.body)
			}
		}
		if fm.bodyLine != c.bodyLine {
			t.Errorf("%s: bodyLine = %d, want %d", c.name, fm.bodyLine, c.bodyLine)
		}
	}
	if fm := parseFrontmatter("---\ntype: A\ntype: B\n---\n"); fm.dupKey != "type" || fm.dupLine != 3 {
		t.Fatalf("duplicate = %q at line %d, want type at line 3", fm.dupKey, fm.dupLine)
	}
	if fm := parseFrontmatter("---\ntype: A\n---\nbody"); fm.head != "---\ntype: A\n---\n" {
		t.Fatalf("head = %q", fm.head)
	}
}

func TestParseTimestamp(t *testing.T) {
	valid := []string{"2026-06-30", "2026-06-30T14:00:00Z", "2026-06-30t14:00:00z", "2026-06-30T14:00:00.123+02:00"}
	for _, s := range valid {
		if _, ok := ParseTimestamp(s); !ok {
			t.Errorf("ParseTimestamp(%q) failed", s)
		}
	}
	// A date-time without an offset, a space separator or prose is invalid.
	invalid := []string{"2026-06-30T14:00:00", "2026-06-30 14:00:00Z", "2026/06/30", "June 30", ""}
	for _, s := range invalid {
		if _, ok := ParseTimestamp(s); ok {
			t.Errorf("ParseTimestamp(%q) accepted an invalid form", s)
		}
	}
	d, _ := ParseTimestamp("2026-06-30")
	if d.Hour() != 0 || d.Location().String() != "UTC" {
		t.Fatalf("a date means 00:00 UTC, got %v", d)
	}
}

func TestTrust(t *testing.T) {
	ev := func(by, at string) Verification { return Verification{By: by, At: at} }
	cases := []struct {
		name string
		c    Concept
		want TrustTier
	}{
		{"none", Concept{}, TrustUnverified},
		{"machine", Concept{Verified: []Verification{ev("process:nightly", "2026-06-02T00:00:00Z")}}, TrustMachineConfirmed},
		{"team is not human", Concept{Verified: []Verification{ev("team:finance", "2026-06-02T00:00:00Z")}}, TrustMachineConfirmed},
		{"human", Concept{Verified: []Verification{ev("process:x", "2026-06-02T00:00:00Z"), ev("human:ana", "2026-06-02T00:00:00Z")}}, TrustHumanReviewed},
		{"review predates change", Concept{
			Generated: &Generated{By: "a/1", At: "2026-06-05T00:00:00Z"},
			Verified:  []Verification{ev("human:ana", "2026-06-02T00:00:00Z")},
		}, TrustUnverified},
		{"same instant counts", Concept{
			Generated: &Generated{By: "a/1", At: "2026-06-05T00:00:00Z"},
			Verified:  []Verification{ev("human:ana", "2026-06-05T00:00:00Z")},
		}, TrustHumanReviewed},
		{"unparseable at ignored", Concept{Verified: []Verification{ev("human:ana", "yesterday")}}, TrustUnverified},
		{"v0.1 timestamp as generation time", Concept{
			Timestamp: "2026-06-05",
			Verified:  []Verification{ev("human:ana", "2026-06-04T00:00:00Z")},
		}, TrustUnverified},
	}
	for _, c := range cases {
		if got := c.c.Trust(); got != c.want {
			t.Errorf("%s: Trust = %q, want %q", c.name, got, c.want)
		}
	}
}
