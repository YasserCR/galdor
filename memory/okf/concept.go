package okf

import (
	"regexp"
	"strings"
	"time"

	yaml "go.yaml.in/yaml/v3"
)

// Concept is one OKF concept document (§3.2, §4): a Markdown file that is
// not reserved and whose frontmatter has a non-empty type. Fields mirror the
// frontmatter keys the specification defines; keys it does not define are
// kept in Extensions, at every level, so a concept read and written back
// keeps them (§4.1).
//
// String fields hold the value as written. A timestamp keeps its source
// form; use ParseTimestamp to compare it. Empty means absent (§11.2).
type Concept struct {
	// ID is the concept's bundle-relative path without the ".md"
	// extension, for example "tables/orders".
	ID string

	// Type is the only required key (§4.1).
	Type        string
	Title       string
	Description string
	// Resource is a URI, or a path (§6.2), for the asset the concept
	// describes.
	Resource string
	Tags     []string

	// Provenance (§5.1).
	Sources     []Source
	UsageWindow *Window

	// Trust (§5.2).
	Generated *Generated
	Verified  []Verification

	// Lifecycle (§5.4, §5.5). Status is the raw value; "" means absent,
	// which reads as stable. SupersededBy is a path (§6.2).
	Status       string
	SupersededBy string
	StaleAfter   string

	// Attested Computation fields (§10.2).
	Runtime     string
	Parameters  []Parameter
	Computation string // a path (§6.2) to the computation file
	Executor    *Executor
	Attester    *Attester

	// Timestamp is the v0.1 key that generated.at replaced. It is read
	// only when Generated has no at (Appendix B).
	Timestamp string

	// Extensions holds top-level keys the specification does not define,
	// decoded into plain Go values.
	Extensions map[string]any

	// Body is the Markdown after the frontmatter block, verbatim.
	Body string

	// links are the ids of the concepts this one points to (§6.4), set
	// when the concept is loaded as part of a bundle.
	links []string
	// supersededID is SupersededBy resolved to a concept id, if it resolves
	// to one.
	supersededID string
	// fm is the frontmatter as read, so Marshal can keep what did not
	// change; nil for a concept built in code.
	fm *frontmatter
}

// Source is one entry of a concept's sources list (§5.1).
type Source struct {
	// ID is the footnote label that attributes claims to this source.
	ID string
	// Resource is required: an absolute URL, a bundle path, or a scope
	// descriptor such as "all queries in project X".
	Resource string
	Title    string
	// Author is an actor (§7).
	Author string
	// UsageCount is how often something used Resource during the usage
	// window; nil when absent.
	UsageCount   *int64
	LastModified string
	// UsageWindow is this entry's own window, overriding the concept's.
	UsageWindow *Window
	Extensions  map[string]any
}

// Window is a { from, to } time range (§5.1).
type Window struct {
	From, To   string
	Extensions map[string]any
}

// Generated records how the current content was made (§5.2). By is
// required; At is the last meaningful change to the content.
type Generated struct {
	By, At     string
	Extensions map[string]any
}

// Verification is one confirmation event (§5.2). Both By and At are
// required; an event missing either is ignored.
type Verification struct {
	By, At     string
	Extensions map[string]any
}

// Parameter is one typed, named hole of an Attested Computation (§10.2).
type Parameter struct {
	Name, Type string
	Required   bool
	Extensions map[string]any
}

// Executor says how to run an Attested Computation (§10.2).
type Executor struct {
	// Resource is a path (§6.2) to run instructions or code.
	Resource string
	// Receipt lists the fields a run must return.
	Receipt    []string
	Extensions map[string]any
}

// Attester is the deterministic check of an Attested Computation (§10.2).
type Attester struct {
	// Resource is a path (§6.2) to the attester code.
	Resource   string
	Extensions map[string]any
}

// TypeAttestedComputation is the concept type of §10.
const TypeAttestedComputation = "Attested Computation"

// Status values (§5.4).
const (
	StatusDraft      = "draft"
	StatusStable     = "stable"
	StatusDeprecated = "deprecated"
)

// TrustTier is a concept's trust tier (§5.3), from lowest to highest.
type TrustTier string

const (
	// TrustUnverified means no current verification event.
	TrustUnverified TrustTier = "unverified"
	// TrustMachineConfirmed means current events from non-human actors only.
	TrustMachineConfirmed TrustTier = "machine-confirmed"
	// TrustHumanReviewed means a current event from a human: actor.
	TrustHumanReviewed TrustTier = "human-reviewed"
)

// rank orders tiers for comparisons; an unknown tier ranks lowest.
func (t TrustTier) rank() int {
	switch t {
	case TrustMachineConfirmed:
		return 1
	case TrustHumanReviewed:
		return 2
	}
	return 0
}

// AtLeast reports whether t is the same tier as min or a higher one.
func (t TrustTier) AtLeast(min TrustTier) bool { return t.rank() >= min.rank() }

// DisplayTitle is Title, or the file name when Title is absent (§4.1).
func (c *Concept) DisplayTitle() string {
	if c.Title != "" {
		return c.Title
	}
	return lastSegment(c.ID)
}

// GeneratedAt is generated.at, falling back to the v0.1 timestamp key when
// generated has no at.
func (c *Concept) GeneratedAt() string {
	if c.Generated != nil && c.Generated.At != "" {
		return c.Generated.At
	}
	if c.Generated == nil {
		return c.Timestamp
	}
	return ""
}

// EffectiveStatus is the concept's status, with an absent value read as
// stable (§5.4). An unknown value is returned as written.
func (c *Concept) EffectiveStatus() string {
	if c.Status == "" {
		return StatusStable
	}
	return c.Status
}

// Current reports whether the concept belongs in results filtered to
// current knowledge: its status is draft or stable. Deprecated concepts and
// unknown status values are not current (§5.4).
func (c *Concept) Current() bool {
	s := c.EffectiveStatus()
	return s == StatusStable || s == StatusDraft
}

// Stale reports whether the concept is stale at now (§5.5): now is at or
// after stale_after. A stale_after value that does not parse is never
// fresh, so it reads as stale; malformed reports that case.
func (c *Concept) Stale(now time.Time) (stale, malformed bool) {
	if c.StaleAfter == "" {
		return false, false
	}
	t, ok := ParseTimestamp(c.StaleAfter)
	if !ok {
		return true, true
	}
	return !now.Before(t), false
}

// Trust computes the concept's trust tier (§5.3) from its current
// verification events. An event is current when its at is at or after
// generated.at, or when the generation time is unknown. Events missing by
// or a parseable at are ignored.
func (c *Concept) Trust() TrustTier {
	return trustOf(c.GeneratedAt(), c.Verified)
}

func trustOf(generatedAt string, events []Verification) TrustTier {
	tier := TrustUnverified
	for _, e := range CurrentVerifications(generatedAt, events) {
		if IsHuman(e.By) {
			return TrustHumanReviewed
		}
		tier = TrustMachineConfirmed
	}
	return tier
}

// CurrentVerifications returns the events that count for the trust tier
// (§5.3): complete events whose at is at or after generatedAt. When
// generatedAt is empty or does not parse, every complete event counts.
func CurrentVerifications(generatedAt string, events []Verification) []Verification {
	gen, haveGen := ParseTimestamp(generatedAt)
	var out []Verification
	for _, e := range events {
		if e.By == "" || e.At == "" {
			continue
		}
		at, ok := ParseTimestamp(e.At)
		if !ok {
			continue
		}
		if haveGen && at.Before(gen) {
			continue
		}
		out = append(out, e)
	}
	return out
}

// IsHuman reports whether an actor (§7) uses the human: scheme, the only
// one that earns the human-reviewed tier.
func IsHuman(actor string) bool { return strings.HasPrefix(actor, "human:") }

var actorRe = regexp.MustCompile(`^([^\s/:]+/\S+|[A-Za-z][A-Za-z0-9+.-]*:\S+)$`)

// ValidActor reports whether s has one of the two actor forms (§7):
// <producer>/<version> or <scheme>:<id>.
func ValidActor(s string) bool { return actorRe.MatchString(s) }

var (
	dateRe     = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	dateTimeRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}[Tt]\d{2}:\d{2}:\d{2}(\.\d+)?([Zz]|[+-]\d{2}:\d{2})$`)
)

// ParseTimestamp parses one of the two timestamp forms of §5: an RFC 3339
// date-time with an offset, or a full date meaning the start of that day in
// UTC. Any other form is invalid.
func ParseTimestamp(s string) (time.Time, bool) {
	switch {
	case dateRe.MatchString(s):
		t, err := time.Parse(time.DateOnly, s)
		return t, err == nil
	case dateTimeRe.MatchString(s):
		t, err := time.Parse(time.RFC3339Nano, strings.ToUpper(s))
		return t, err == nil
	}
	return time.Time{}, false
}

// isDateOnly reports whether a timestamp uses the date-only form.
func isDateOnly(s string) bool { return dateRe.MatchString(s) }

// --- decoding ---------------------------------------------------------------

// definedKeys are the top-level concept keys the specification defines,
// plus the v0.1 timestamp.
var definedKeys = map[string]bool{
	"type": true, "title": true, "description": true, "resource": true,
	"tags": true, "sources": true, "usage_window": true, "generated": true,
	"verified": true, "status": true, "superseded_by": true,
	"stale_after": true, "runtime": true, "parameters": true,
	"computation": true, "executor": true, "attester": true,
	"timestamp": true,
}

// decodeConcept builds a Concept from a parsed frontmatter mapping. It never
// fails: family entries missing a required key are dropped and reported
// (§11.2 rule 3), and every other shape problem is reported and the value
// skipped.
func decodeConcept(id string, fm *frontmatter) (*Concept, []Problem) {
	m := fm.node
	d := decoder{where: id + ".md"}
	c := &Concept{ID: id, Body: fm.body, fm: fm}
	c.Type = d.str(m, "type")
	c.Title = d.str(m, "title")
	c.Description = d.str(m, "description")
	c.Resource = d.str(m, "resource")
	c.Tags = d.tags(m)
	c.Sources = d.sources(mapGet(m, "sources"))
	c.UsageWindow = d.window(mapGet(m, "usage_window"), "usage_window")
	c.Generated = d.generated(mapGet(m, "generated"))
	c.Verified = d.verified(mapGet(m, "verified"))
	c.Status = d.str(m, "status")
	c.SupersededBy = d.str(m, "superseded_by")
	c.StaleAfter = d.str(m, "stale_after")
	c.Runtime = d.str(m, "runtime")
	c.Parameters = d.parameters(mapGet(m, "parameters"))
	c.Computation = d.str(m, "computation")
	c.Executor = d.executor(mapGet(m, "executor"))
	c.Attester = d.attester(mapGet(m, "attester"))
	c.Timestamp = d.str(m, "timestamp")
	c.Extensions = extensions(m, definedKeys)
	return c, d.problems
}

// decoder accumulates shape problems while reading a concept.
type decoder struct {
	where    string
	problems []Problem
}

func (d *decoder) warn(code, msg string) {
	d.problems = append(d.problems, Problem{Where: d.where, Severity: SeverityWarning, Code: code, Message: msg})
}

// str reads a scalar key. A value of another shape reads as absent;
// Validate reports it.
func (d *decoder) str(m *yaml.Node, key string) string {
	v, _ := scalar(mapGet(m, key))
	return v
}

// tags reads the tags list. A scalar is one tag, never split at commas
// (§11.2); items that are not scalars are skipped.
func (d *decoder) tags(m *yaml.Node) []string {
	var out []string
	for _, n := range items(mapGet(m, "tags")) {
		if v, ok := scalar(n); ok {
			out = append(out, v)
		}
	}
	return out
}

func (d *decoder) sources(n *yaml.Node) []Source {
	var out []Source
	for i, e := range items(n) {
		field := "sources[" + itoa(i) + "]"
		res, _ := scalar(mapGet(e, "resource"))
		if e.Kind != yaml.MappingNode || res == "" {
			d.warn("W106", field+" needs a resource; ignored (section 5.1)")
			continue
		}
		s := Source{Resource: res}
		s.ID, _ = scalar(mapGet(e, "id"))
		s.Title, _ = scalar(mapGet(e, "title"))
		s.Author, _ = scalar(mapGet(e, "author"))
		s.LastModified, _ = scalar(mapGet(e, "last_modified"))
		if uc := mapGet(e, "usage_count"); !blank(uc) {
			if v, ok := generic(uc).(int64); ok {
				s.UsageCount = &v
			} else {
				d.warn("W117", field+".usage_count is not an integer; ignored (section 5.1)")
			}
		}
		s.UsageWindow = d.window(mapGet(e, "usage_window"), field+".usage_window")
		s.Extensions = extensions(e, sourceKeys)
		out = append(out, s)
	}
	return out
}

var sourceKeys = map[string]bool{
	"id": true, "resource": true, "title": true, "author": true,
	"usage_count": true, "last_modified": true, "usage_window": true,
}

func (d *decoder) window(n *yaml.Node, field string) *Window {
	if blank(n) {
		return nil
	}
	from, _ := scalar(mapGet(n, "from"))
	to, _ := scalar(mapGet(n, "to"))
	if n.Kind != yaml.MappingNode || from == "" || to == "" {
		d.warn("W101", field+" is a { from, to } mapping of timestamps; ignored (section 5.1)")
		return nil
	}
	return &Window{From: from, To: to, Extensions: extensions(n, fromToKeys)}
}

var (
	fromToKeys   = map[string]bool{"from": true, "to": true}
	byAtKeys     = map[string]bool{"by": true, "at": true}
	paramKeys    = map[string]bool{"name": true, "type": true, "required": true}
	executorKeys = map[string]bool{"resource": true, "receipt": true}
	resourceKeys = map[string]bool{"resource": true}
)

func (d *decoder) generated(n *yaml.Node) *Generated {
	n = deref(n)
	if blank(n) {
		return nil
	}
	by, _ := scalar(mapGet(n, "by"))
	if n.Kind != yaml.MappingNode || by == "" {
		d.warn("W102", "generated is a mapping with a by field; ignored (section 5.2)")
		return nil
	}
	at, _ := scalar(mapGet(n, "at"))
	return &Generated{By: by, At: at, Extensions: extensions(n, byAtKeys)}
}

func (d *decoder) verified(n *yaml.Node) []Verification {
	var out []Verification
	for i, e := range items(n) {
		by, _ := scalar(mapGet(e, "by"))
		at, _ := scalar(mapGet(e, "at"))
		if e.Kind != yaml.MappingNode || by == "" || at == "" {
			d.warn("W104", "verified["+itoa(i)+"] needs by and at; ignored (section 5.2)")
			continue
		}
		out = append(out, Verification{By: by, At: at, Extensions: extensions(e, byAtKeys)})
	}
	return out
}

func (d *decoder) parameters(n *yaml.Node) []Parameter {
	var out []Parameter
	for i, e := range items(n) {
		name, _ := scalar(mapGet(e, "name"))
		typ, _ := scalar(mapGet(e, "type"))
		if e.Kind != yaml.MappingNode || name == "" || typ == "" {
			d.warn("W113", "parameters["+itoa(i)+"] needs name and type; ignored (section 10.2)")
			continue
		}
		required, _ := generic(mapGet(e, "required")).(bool)
		out = append(out, Parameter{Name: name, Type: typ, Required: required, Extensions: extensions(e, paramKeys)})
	}
	return out
}

func (d *decoder) executor(n *yaml.Node) *Executor {
	n = deref(n)
	if blank(n) {
		return nil
	}
	res, _ := scalar(mapGet(n, "resource"))
	if n.Kind != yaml.MappingNode || res == "" {
		d.warn("W114", "executor is a mapping with a resource field; ignored (section 10.2)")
		return nil
	}
	e := &Executor{Resource: res, Extensions: extensions(n, executorKeys)}
	for _, r := range items(mapGet(n, "receipt")) {
		if v, ok := scalar(r); ok {
			e.Receipt = append(e.Receipt, v)
		}
	}
	return e
}

func (d *decoder) attester(n *yaml.Node) *Attester {
	n = deref(n)
	if blank(n) {
		return nil
	}
	res, _ := scalar(mapGet(n, "resource"))
	if n.Kind != yaml.MappingNode || res == "" {
		d.warn("W114", "attester is a mapping with a resource field; ignored (section 10.2)")
		return nil
	}
	return &Attester{Resource: res, Extensions: extensions(n, resourceKeys)}
}

// extensions collects the keys of a mapping that are not in known.
func extensions(m *yaml.Node, known map[string]bool) map[string]any {
	m = deref(m)
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	var out map[string]any
	for i := 0; i+1 < len(m.Content); i += 2 {
		k := m.Content[i].Value
		if known[k] {
			continue
		}
		if out == nil {
			out = make(map[string]any)
		}
		out[k] = generic(m.Content[i+1])
	}
	return out
}
