package okf

import (
	"io/fs"
	"maps"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/YasserCR/galdor/pkg/memory"
)

// Metadata keys set on every memory.Document and memory.Chunk built from a
// concept. Values are strings. List values (tags, outlinks) are joined with
// ListSep; split them with SplitList.
const (
	MetaType      = "type"
	MetaTitle     = "title" // title, or the file name when absent
	MetaDesc      = "description"
	MetaTags      = "tags"     // joined with ListSep
	MetaResource  = "resource" // as written
	MetaConceptID = "concept_id"
	MetaOutlinks  = "outlinks" // concept ids (§6.4), joined with ListSep
	// MetaGeneratedAt is generated.at as written, or the v0.1 timestamp
	// key when generated has no at.
	MetaGeneratedAt = "generated_at"
	MetaGeneratedBy = "generated_by"
	// MetaStatus is the effective status (§5.4): "stable" when absent,
	// otherwise the value as written.
	MetaStatus = "status"
	// MetaTrust is the trust tier (§5.3): "unverified",
	// "machine-confirmed" or "human-reviewed".
	MetaTrust      = "trust"
	MetaStaleAfter = "stale_after" // as written
	// MetaSupersededBy is superseded_by resolved to a concept id when it
	// names a concept in the bundle, otherwise the value as written.
	MetaSupersededBy = "superseded_by"
	// MetaSection labels a chunk carved from a conventional body section
	// (§4.2): "schema", "examples" or "computation", or "citations" for a
	// v0.1 citation list. Only set on per-section chunks, which exist when
	// a concept is large enough to split by heading.
	MetaSection = "section"
	// MetaExtraPrefix prefixes top-level extension keys (§4.1) that hold
	// a scalar value: `x-acme-owner: data-team` becomes
	// Metadata["fm.x-acme-owner"] = "data-team". The full extension
	// values, nested ones included, are in Concept.Extensions.
	MetaExtraPrefix = "fm."
)

// ListSep joins list values in metadata. A tag may contain a comma (§11.2
// forbids splitting a scalar tag at commas), so lists use a newline.
const ListSep = "\n"

// SplitList splits a list-valued metadata entry (MetaTags, MetaOutlinks).
func SplitList(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ListSep)
}

// chunkCharThreshold: concept bodies longer than this are split by their
// top-level `#` headings so deep sections stay independently retrievable.
const chunkCharThreshold = 1200

var nonSlugRe = regexp.MustCompile(`[^a-z0-9]+`)

// Bundle is a parsed OKF bundle: its concepts, the reserved index.md and
// log.md files, and the bundle graph. Load returns only the concepts as
// retrieval documents; LoadBundle returns the whole Bundle.
type Bundle struct {
	// Version is the okf_version declared by the root index.md (§8.1), or
	// "" when the bundle declares none.
	Version string

	// All holds the bundle's concepts (§3.2), in path order.
	All []*Concept

	// Concepts holds the memory.Document form of each concept in All, as
	// LoadBundle read it. WriteBundle writes a document changed or added
	// here back to its concept's file.
	//
	// Deprecated: use All for the typed concepts and Documents for this
	// form.
	Concepts []memory.Document

	// Indexes maps a bundle-relative directory ("" = root) to its parsed
	// index.md. Use IndexFor to get a synthesized index for a directory
	// that has none.
	Indexes map[string]Index

	// Logs maps a bundle-relative directory ("" = root) to its log.md.
	Logs map[string]Log

	// Assets are the bundle-relative paths of non-Markdown files (§3.2).
	Assets []string

	// Skipped are the .md files that are not concepts: no frontmatter, no
	// type, or a frontmatter block that does not parse.
	Skipped []string

	// Warnings collects every non-fatal issue found while loading.
	Warnings []string

	// loaded holds the memory.Document form of each concept as LoadBundle
	// read it, keyed by concept id, so WriteBundle applies only the
	// documents in Concepts that were changed after loading.
	loaded map[string]memory.Document

	// files are all Markdown files read, for Validate.
	files []*mdFile
	ix    bundleIndex
	// computations holds each Attested Computation's computation (§10.3).
	computations map[string]ComputationSource

	graphOnce sync.Once
	outAdj    map[string][]string
	inAdj     map[string][]string

	conceptOnce sync.Once
	conceptByID map[string]*Concept
}

// mdFile is one Markdown file of the bundle.
type mdFile struct {
	path    string // bundle-relative, with .md
	fm      frontmatter
	concept *Concept  // set when the file is a concept
	decode  []Problem // shape problems found while decoding the concept
	readErr error
}

// Load reads an OKF bundle from a directory and returns its concepts as
// memory.Documents, plus non-fatal warnings. Only an unreadable bundle root
// is an error. Symbolic links that leave the bundle root are not followed.
func Load(root string) ([]memory.Document, []string, error) {
	b, err := LoadBundle(root)
	if err != nil {
		return nil, nil, err
	}
	return b.Documents(), b.Warnings, nil
}

// LoadFS is Load over an fs.FS, so a bundle can be embedded (go:embed) or
// served from any filesystem. root is the path within fsys to treat as the
// bundle root ("." for the FS root).
func LoadFS(fsys fs.FS, root string) ([]memory.Document, []string, error) {
	b, err := LoadBundleFS(fsys, root)
	if err != nil {
		return nil, nil, err
	}
	return b.Documents(), b.Warnings, nil
}

// LoadBundle reads a complete OKF bundle from a directory. Only an
// unreadable bundle root is an error; everything else is reported through
// Bundle.Warnings, because consumers never reject a bundle (§11.2).
// Symbolic links that leave the bundle root are not followed (§3.2).
func LoadBundle(root string) (*Bundle, error) {
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	return LoadBundleFS(r.FS(), ".")
}

// LoadBundleFS is LoadBundle over an fs.FS. root is the path within fsys to
// treat as the bundle root.
func LoadBundleFS(fsys fs.FS, root string) (*Bundle, error) {
	b := &Bundle{
		Indexes:      make(map[string]Index),
		Logs:         make(map[string]Log),
		computations: make(map[string]ComputationSource),
		ix:           bundleIndex{files: make(map[string]bool), dirs: make(map[string]bool)},
	}
	var mdPaths []string
	err := fs.WalkDir(fsys, root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == root {
				return err
			}
			b.Warnings = append(b.Warnings, relTo(root, p)+": "+err.Error())
			return nil
		}
		rel := relTo(root, p)
		if p != root && strings.HasPrefix(d.Name(), ".") {
			// Dot-paths are not part of the bundle (§3.2).
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if rel != "" {
				b.ix.dirs[rel] = true
			}
			return nil
		}
		b.ix.files[rel] = true
		if strings.HasSuffix(rel, ".md") {
			mdPaths = append(mdPaths, rel)
		} else {
			b.Assets = append(b.Assets, rel)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(mdPaths)
	sort.Strings(b.Assets)

	read := func(rel string) (string, error) {
		data, err := fs.ReadFile(fsys, path.Join(root, rel))
		return string(data), err
	}

	// The root index comes first: its okf_version decides whether the v0.2
	// compatibility rules apply (§12.1).
	if b.ix.files["index.md"] {
		text, err := read("index.md")
		if err != nil {
			b.Warnings = append(b.Warnings, "index.md: "+err.Error())
		} else {
			b.Indexes[""] = parseIndex("", text)
			b.Version = b.Indexes[""].Version
		}
	}
	b.ix.rootFallback = rootFallbackFor(b.Version)
	b.Warnings = append(b.Warnings, versionWarnings(b.Version, b.ix.files["index.md"])...)

	for _, rel := range mdPaths {
		switch path.Base(rel) {
		case "index.md":
			if rel == "index.md" {
				continue
			}
			text, err := read(rel)
			if err != nil {
				b.Warnings = append(b.Warnings, rel+": "+err.Error())
				continue
			}
			idx := parseIndex(dirOfID(strings.TrimSuffix(rel, ".md")), text)
			b.Indexes[idx.Dir] = idx
		case "log.md":
			text, err := read(rel)
			if err != nil {
				b.Warnings = append(b.Warnings, rel+": "+err.Error())
				continue
			}
			lg := parseLog(dirOfID(strings.TrimSuffix(rel, ".md")), text)
			b.Logs[lg.Dir] = lg
		default:
			b.readConcept(rel, read)
		}
	}
	b.linkConcepts()
	b.locateComputations(read)
	b.Concepts = b.Documents()
	b.loaded = make(map[string]memory.Document, len(b.All))
	for _, d := range b.Documents() {
		b.loaded[documentID(d)] = d
	}
	return b, nil
}

// readConcept reads one non-reserved Markdown file and, when it is a
// concept (§3.2), decodes it.
func (b *Bundle) readConcept(rel string, read func(string) (string, error)) {
	f := &mdFile{path: rel}
	b.files = append(b.files, f)
	text, err := read(rel)
	if err != nil {
		f.readErr = err
		b.Warnings = append(b.Warnings, rel+": "+err.Error())
		return
	}
	f.fm = parseFrontmatter(text)
	switch f.fm.state {
	case fmAbsent:
		b.skip(rel, "not a concept: the file has no frontmatter")
		return
	case fmInvalid:
		b.skip(rel, "not a concept: frontmatter does not parse as a YAML mapping: "+f.fm.problem)
		return
	case fmDuplicate:
		b.skip(rel, "not a concept: frontmatter repeats the key "+f.fm.dupKey)
		return
	}
	typ := mapGet(f.fm.node, "type")
	if v, ok := scalar(typ); !ok || !isStr(typ) || strings.TrimSpace(v) == "" {
		b.skip(rel, "not a concept: the frontmatter has no non-empty type")
		return
	}
	f.concept, f.decode = decodeConcept(strings.TrimSuffix(rel, ".md"), &f.fm)
	b.All = append(b.All, f.concept)
	for _, p := range f.decode {
		b.Warnings = append(b.Warnings, rel+": "+p.Message)
	}
}

func (b *Bundle) skip(rel, why string) {
	b.Skipped = append(b.Skipped, rel)
	b.Warnings = append(b.Warnings, rel+": "+why)
}

// linkConcepts resolves every concept's links and path fields into graph
// edges (§6.4).
func (b *Bundle) linkConcepts() {
	isConcept := make(map[string]bool, len(b.All))
	for _, c := range b.All {
		isConcept[c.ID+".md"] = true
	}
	for _, c := range b.All {
		from := c.ID + ".md"
		seen := map[string]bool{c.ID: true}
		add := func(target string) {
			id := strings.TrimSuffix(target, ".md")
			if isConcept[target] && !seen[id] {
				seen[id] = true
				c.links = append(c.links, id)
			}
		}
		for _, l := range bodyLinks(c.Body) {
			target, kind := b.ix.resolve(from, l.target, false)
			switch kind {
			case resolveFound:
				add(target)
			case resolveMissing:
				b.Warnings = append(b.Warnings, from+": broken link -> "+l.target)
			}
		}
		for _, v := range pathFields(c) {
			if target, kind := b.ix.resolve(from, v.value, true); kind == resolveFound || kind == resolveFallback {
				add(target)
			}
		}
		if c.SupersededBy != "" {
			if target, kind := b.ix.resolve(from, c.SupersededBy, true); (kind == resolveFound || kind == resolveFallback) && isConcept[target] {
				c.supersededID = strings.TrimSuffix(target, ".md")
			}
		}
	}
}

// pathField is one path-field value of a concept (§6.2).
type pathField struct {
	name, value string
}

// pathFields lists a concept's path-field values. A sources[].resource
// holding whitespace is a scope descriptor, not a path (§5.1).
func pathFields(c *Concept) []pathField {
	var out []pathField
	addField := func(name, v string) {
		if v != "" {
			out = append(out, pathField{name, v})
		}
	}
	addField("resource", c.Resource)
	for i, s := range c.Sources {
		if !strings.ContainsAny(s.Resource, " \t\n") {
			addField("sources["+itoa(i)+"].resource", s.Resource)
		}
	}
	addField("computation", c.Computation)
	if c.Executor != nil {
		addField("executor.resource", c.Executor.Resource)
	}
	if c.Attester != nil {
		addField("attester.resource", c.Attester.Resource)
	}
	addField("superseded_by", c.SupersededBy)
	return out
}

// versionWarnings reports a missing or unfamiliar okf_version. Consumers
// still read the bundle best-effort (§12).
func versionWarnings(version string, haveRoot bool) []string {
	switch {
	case !haveRoot:
		return []string{"no root index.md: okf_version unknown"}
	case version == "":
		return []string{"index.md: missing okf_version"}
	}
	v, ok := versionTuple(version)
	if !ok || compareVersion(v, versionTupleMust(SpecVersion)) > 0 {
		return []string{"index.md: okf_version " + version + " is newer than or unknown to this module (" + SpecVersion + "); reading it best-effort"}
	}
	return nil
}

// SpecVersion is the OKF version this package implements.
const SpecVersion = "0.3"

func versionTupleMust(s string) []int {
	v, _ := versionTuple(s)
	return v
}

// Documents returns the concepts as memory.Documents for retrieval, in
// path order.
func (b *Bundle) Documents() []memory.Document {
	docs := make([]memory.Document, 0, len(b.All))
	for _, c := range b.All {
		docs = append(docs, c.Document())
	}
	return docs
}

// Document converts the concept to a memory.Document: the body as text and
// the frontmatter summarized under the Meta* keys.
func (c *Concept) Document() memory.Document {
	meta := map[string]string{
		MetaType:        c.Type,
		MetaTitle:       c.DisplayTitle(),
		MetaDesc:        c.Description,
		MetaTags:        strings.Join(c.Tags, ListSep),
		MetaResource:    c.Resource,
		MetaConceptID:   c.ID,
		MetaOutlinks:    strings.Join(c.links, ListSep),
		MetaGeneratedAt: c.GeneratedAt(),
		MetaStatus:      c.EffectiveStatus(),
		MetaTrust:       string(c.Trust()),
		MetaStaleAfter:  c.StaleAfter,
	}
	if c.Generated != nil {
		meta[MetaGeneratedBy] = c.Generated.By
	}
	if c.SupersededBy != "" {
		meta[MetaSupersededBy] = c.SupersededBy
		if c.supersededID != "" {
			meta[MetaSupersededBy] = c.supersededID
		}
	}
	for k, v := range c.Extensions {
		switch t := v.(type) {
		case string:
			meta[MetaExtraPrefix+k] = t
		case bool, int64, float64:
			meta[MetaExtraPrefix+k] = scalarText(t)
		}
	}
	return memory.Document{
		ID:       c.ID,
		Source:   c.ID + ".md",
		Text:     strings.TrimLeft(c.Body, "\r\n"),
		Metadata: meta,
	}
}

// Links returns the ids of the concepts this concept points to through
// links and path fields (§6.4). It is set for concepts loaded as part of a
// bundle.
func (c *Concept) Links() []string { return append([]string(nil), c.links...) }

// ChunkConcepts turns documents into retrieval chunks, concept-first: one
// chunk per concept, unless the body is large, in which case it is split by
// top-level `#` headings. Every chunk's text is prefixed with the concept's
// title, description, tags and resource so a lexical (BM25) index matches
// on them even though they live in frontmatter.
func ChunkConcepts(docs []memory.Document) []memory.Chunk {
	var chunks []memory.Chunk
	for _, d := range docs {
		header := chunkHeader(d)
		if len(d.Text) <= chunkCharThreshold {
			chunks = append(chunks, memory.Chunk{
				ID:         d.ID,
				DocumentID: d.ID,
				Index:      0,
				Text:       header + "\n" + d.Text,
				Metadata:   d.Metadata,
			})
			continue
		}
		idx := 0
		for _, sec := range splitByHeading(d.Text) {
			if strings.TrimSpace(sec.text) == "" {
				continue
			}
			slug := strings.Trim(nonSlugRe.ReplaceAllString(strings.ToLower(sec.heading), "-"), "-")
			if slug == "" {
				slug = "body"
			}
			crumb := d.ID
			if sec.heading != "" {
				crumb = d.ID + " > " + sec.heading
			}
			// A conventional section heading tags the chunk so callers can
			// filter by section. Only then is the metadata copied; other
			// chunks share the document's map.
			meta := d.Metadata
			if sc := conventionalSection(sec.heading); sc != "" {
				meta = cloneMeta(d.Metadata)
				meta[MetaSection] = sc
			}
			chunks = append(chunks, memory.Chunk{
				ID:         d.ID + "#" + slug,
				DocumentID: d.ID,
				Index:      idx,
				Text:       header + "\n" + crumb + "\n" + sec.text,
				Metadata:   meta,
			})
			idx++
		}
	}
	return chunks
}

func chunkHeader(d memory.Document) string {
	h := d.Metadata[MetaTitle] + ". " + d.Metadata[MetaDesc] +
		" tags: " + strings.Join(SplitList(d.Metadata[MetaTags]), ", ")
	if res := d.Metadata[MetaResource]; res != "" {
		h += " resource: " + res
	}
	return h
}

// conventionalSection maps a top-level heading to its conventional section
// label (§4.2), or "" when the heading is not one of them. "citations" is
// the v0.1 body citation list.
func conventionalSection(heading string) string {
	switch h := strings.ToLower(strings.TrimSpace(heading)); h {
	case "schema", "examples", "computation", "citations":
		return h
	}
	return ""
}

// cloneMeta copies a metadata map so a per-chunk key can be added without
// mutating the map shared by the document and its other chunks.
func cloneMeta(m map[string]string) map[string]string {
	out := make(map[string]string, len(m)+1)
	maps.Copy(out, m)
	return out
}

// relTo returns p relative to root, using forward slashes. The root itself
// is "".
func relTo(root, p string) string {
	if root == "." || root == "" {
		if p == "." {
			return ""
		}
		return p
	}
	rel := strings.TrimPrefix(p, root)
	return strings.TrimPrefix(rel, "/")
}

func lastSegment(id string) string {
	if i := strings.LastIndexByte(id, '/'); i >= 0 {
		return id[i+1:]
	}
	return id
}
