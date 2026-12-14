package main

import (
	"fmt"
	"strings"
)

// addedLine is a line a diff adds, with its number in the new file.
type addedLine struct {
	File string
	Line int
	Text string
}

// parseDiff returns the lines a unified diff adds.
func parseDiff(diff string) ([]addedLine, error) {
	var (
		out  []addedLine
		file string
		next int // number of the next line in the new file
	)
	for _, l := range strings.Split(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "+++ "):
			file = strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(l, "+++ ")), "b/")
		case strings.HasPrefix(l, "--- "), strings.HasPrefix(l, "diff "), strings.HasPrefix(l, "index "):
		case strings.HasPrefix(l, "@@"):
			var oldStart, newStart int
			if _, err := fmt.Sscanf(hunkRange(l), "-%d +%d", &oldStart, &newStart); err != nil {
				return nil, fmt.Errorf("bad hunk header %q", l)
			}
			next = newStart
		case strings.HasPrefix(l, "+"):
			out = append(out, addedLine{File: file, Line: next, Text: l[1:]})
			next++
		case strings.HasPrefix(l, " "):
			next++
		}
	}
	return out, nil
}

// hunkRange turns "@@ -14,9 +14,18 @@ ..." into "-14 +14".
func hunkRange(header string) string {
	f := strings.Fields(header)
	if len(f) < 3 {
		return ""
	}
	old, _, _ := strings.Cut(f[1], ",")
	cur, _, _ := strings.Cut(f[2], ",")
	return old + " " + cur
}
