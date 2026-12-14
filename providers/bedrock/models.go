package bedrock

import (
	"strconv"
	"strings"
)

// claudeVersion is the family and version parsed from a Bedrock model ID
// that names a Claude model. ok is false for any other ID: models from
// other vendors and opaque ARNs such as application inference profiles.
type claudeVersion struct {
	family string // "opus", "sonnet", "haiku", "fable", "mythos"
	major  int
	minor  int
	legacy bool // the claude-3* generation (family after the version)
	ok     bool
}

// parseClaudeModel reads Bedrock IDs such as "global.anthropic.claude-opus-5-5",
// "anthropic.claude-opus-4-6-v1", "us.anthropic.claude-haiku-4-5-20251001-v1:0"
// and inference profile ARNs that end in one of them. Everything before
// "claude-" is ignored.
func parseClaudeModel(id string) claudeVersion {
	_, rest, found := strings.Cut(id, "claude-")
	if !found {
		return claudeVersion{}
	}
	parts := strings.Split(rest, "-")
	if len(parts) == 0 || parts[0] == "" {
		return claudeVersion{}
	}
	if _, err := strconv.Atoi(parts[0]); err == nil {
		return claudeVersion{legacy: true, ok: true}
	}
	if len(parts) < 2 {
		return claudeVersion{}
	}
	major, err := strconv.Atoi(parts[1])
	if err != nil {
		return claudeVersion{}
	}
	v := claudeVersion{family: parts[0], major: major, ok: true}
	// A third part of one or two digits is the minor version; an
	// eight-digit one is a snapshot date, and "v1" a Bedrock revision.
	if len(parts) > 2 && len(parts[2]) <= 2 {
		if minor, err := strconv.Atoi(parts[2]); err == nil {
			v.minor = minor
		}
	}
	return v
}

func (v claudeVersion) atLeast(major, minor int) bool {
	return v.major > major || (v.major == major && v.minor >= minor)
}

// adaptiveThinking reports whether the model is a Claude 4.6 or later,
// which takes adaptive thinking and an effort level instead of a thinking
// budget. Every other ID keeps the budget-based reasoning_config.
func adaptiveThinking(model string) bool {
	v := parseClaudeModel(model)
	return v.ok && !v.legacy && v.atLeast(4, 6)
}

// forcedToolChoiceUnsupported reports whether the model rejects a forced
// tool choice with a 400: Claude Opus and Sonnet from 5.5, Claude Fable
// and Mythos from 5.1.
func forcedToolChoiceUnsupported(model string) bool {
	v := parseClaudeModel(model)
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
