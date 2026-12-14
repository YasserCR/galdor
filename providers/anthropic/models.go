package anthropic

import (
	"strconv"
	"strings"
)

// modelVersion is the family and version parsed from a Claude model ID.
// ok is false when the ID doesn't follow a known pattern; callers then
// assume the current API surface, which is what a model released after
// this code was written will most likely expect.
type modelVersion struct {
	family string // "opus", "sonnet", "haiku", "fable", "mythos"
	major  int
	minor  int
	legacy bool // the claude-3* generation (family after the version)
	ok     bool
}

// parseModel reads IDs such as "claude-opus-5-5", "claude-haiku-4-5-20251001",
// "claude-sonnet-4-20250514" and "claude-3-5-haiku-20241022". Anything
// before "claude-" (a gateway prefix) is ignored.
func parseModel(id string) modelVersion {
	_, rest, found := strings.Cut(id, "claude-")
	if !found {
		return modelVersion{}
	}
	parts := strings.Split(rest, "-")
	if len(parts) == 0 || parts[0] == "" {
		return modelVersion{}
	}
	if _, err := strconv.Atoi(parts[0]); err == nil {
		return modelVersion{legacy: true, ok: true}
	}
	if len(parts) < 2 {
		return modelVersion{}
	}
	major, err := strconv.Atoi(parts[1])
	if err != nil {
		return modelVersion{}
	}
	v := modelVersion{family: parts[0], major: major, ok: true}
	// A third numeric part of one or two digits is the minor version; an
	// eight-digit one is a snapshot date ("claude-sonnet-4-20250514").
	if len(parts) > 2 && len(parts[2]) <= 2 {
		if minor, err := strconv.Atoi(parts[2]); err == nil {
			v.minor = minor
		}
	}
	return v
}

func (v modelVersion) atLeast(major, minor int) bool {
	return v.major > major || (v.major == major && v.minor >= minor)
}

// budgetThinkingOnly reports whether the model takes extended thinking
// only as {type: "enabled", budget_tokens: N}. Models before 4.6 (Haiku
// 4.5, Opus 4.5, the 3.x generation) do; from 4.6 on, thinking is
// adaptive and budget_tokens is deprecated or rejected.
func budgetThinkingOnly(model string) bool {
	v := parseModel(model)
	if !v.ok {
		return false
	}
	return v.legacy || !v.atLeast(4, 6)
}

// forcedToolChoiceUnsupported reports whether the model rejects a forced
// tool_choice ({type: "any"} or {type: "tool"}) with a 400: Claude Opus
// and Sonnet from 5.5, Claude Fable and Mythos from 5.1.
func forcedToolChoiceUnsupported(model string) bool {
	v := parseModel(model)
	if !v.ok || v.legacy {
		return false
	}
	switch v.family {
	case "opus", "sonnet":
		return v.atLeast(5, 5)
	case "fable", "mythos":
		return v.atLeast(5, 1)
	}
	return false
}
