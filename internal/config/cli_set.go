package config

import (
	"errors"
	"io"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// cliSetPathErrorCategory names a CLI assignment syntax failure. It is a fixed
// label so callers can report the failure without echoing the raw argument,
// whose right-hand side may be a credential.
type cliSetPathErrorCategory string

const (
	cliSetErrEmptySegment      cliSetPathErrorCategory = "empty path segment"
	cliSetErrMissingEquals     cliSetPathErrorCategory = "missing '='"
	cliSetErrInvalidSegment    cliSetPathErrorCategory = "invalid character in path segment"
	cliSetErrUnterminatedQuote cliSetPathErrorCategory = "unterminated quoted path segment"
	cliSetErrInvalidQuote      cliSetPathErrorCategory = "invalid quoted path segment"
	cliSetErrTrailingText      cliSetPathErrorCategory = "text after quoted path segment"
)

// cliSetPathError reports a CLI assignment syntax failure. It carries only the
// failure category: a malformed argument may be a secret pasted without its
// '=', which the parser cannot tell apart from a path, so no parsed segment is
// echoed either.
type cliSetPathError struct {
	category cliSetPathErrorCategory
}

func (e *cliSetPathError) Error() string {
	return "invalid assignment: " + string(e.category)
}

func newCLISetPathError(category cliSetPathErrorCategory) *cliSetPathError {
	return &cliSetPathError{category: category}
}

// parseCLISetPath splits a CLI assignment of the form
// path.to.key=value into its dotted key segments and the verbatim right-hand
// side. A segment is either unquoted or a complete double-quoted Go string
// literal (per strconv.Unquote); a quoted segment must be followed directly by
// '.' or '='. Unquoted segments cannot be empty or contain quotes, brackets,
// whitespace, or non-graphic runes. Dots separate segments, the first unquoted
// '=' ends the path, and everything after it is returned unchanged, so no
// indexing, comma splitting, or expansion is applied to either side. A syntax
// error reports only its category, never the parsed segments.
func parseCLISetPath(raw string) ([]string, string, error) {
	segs := make([]string, 0, 4)
	i := 0
	for {
		if i < len(raw) && raw[i] == '"' {
			seg, next, err := scanCLISetQuoted(raw, i)
			if err != nil {
				return nil, "", err
			}
			segs = append(segs, seg)
			i = next
			if i < len(raw) && raw[i] != '=' && raw[i] != '.' {
				return nil, "", newCLISetPathError(cliSetErrTrailingText)
			}
		} else {
			start := i
			for i < len(raw) && raw[i] != '.' && raw[i] != '=' {
				r, size := utf8.DecodeRuneInString(raw[i:])
				if !cliSetBareRuneAllowed(r, size) {
					return nil, "", newCLISetPathError(cliSetErrInvalidSegment)
				}
				i += size
			}
			if i == start {
				return nil, "", newCLISetPathError(cliSetErrEmptySegment)
			}
			segs = append(segs, raw[start:i])
		}

		if i == len(raw) {
			return nil, "", newCLISetPathError(cliSetErrMissingEquals)
		}
		if raw[i] == '=' {
			return segs, raw[i+1:], nil
		}
		i++ // skip the segment separator
	}
}

// scanCLISetQuoted unquotes the double-quoted segment starting at raw[start]
// and returns it with the index just past the closing quote. Both the literal
// and the unquoted result must be valid UTF-8: an escape such as \xff would
// otherwise yield an invalid byte that merges distinct raw keys.
func scanCLISetQuoted(raw string, start int) (string, int, error) {
	i := start + 1
	for i < len(raw) {
		switch raw[i] {
		case '\\':
			i += 2
			continue
		case '"':
			literal := raw[start : i+1]
			if !utf8.ValidString(literal) {
				return "", 0, newCLISetPathError(cliSetErrInvalidQuote)
			}
			seg, err := strconv.Unquote(literal)
			if err != nil || !utf8.ValidString(seg) {
				return "", 0, newCLISetPathError(cliSetErrInvalidQuote)
			}
			return seg, i + 1, nil
		}
		i++
	}
	return "", 0, newCLISetPathError(cliSetErrUnterminatedQuote)
}

func cliSetBareRuneAllowed(r rune, size int) bool {
	if r == utf8.RuneError && size == 1 {
		return false
	}
	if r == '"' || r == '\'' || r == '[' || r == ']' {
		return false
	}
	return unicode.IsGraphic(r) && !unicode.IsSpace(r)
}

// renderCLISetPath joins segs into a dotted path. A segment is quoted with
// strconv.Quote when it is empty or contains '.', '=', brackets, quotes,
// whitespace, or a non-graphic rune, so a hostile key cannot be mistaken for a
// separator. Invalid UTF-8 is also quoted, but the scanner rejects the escape
// it produces, so such a segment cannot round-trip.
func renderCLISetPath(segs []string) string {
	parts := make([]string, len(segs))
	for i, seg := range segs {
		if cliSetSegNeedsQuote(seg) {
			parts[i] = strconv.Quote(seg)
			continue
		}
		parts[i] = seg
	}
	return strings.Join(parts, ".")
}

func cliSetSegNeedsQuote(seg string) bool {
	if seg == "" || !utf8.ValidString(seg) {
		return true
	}
	if strings.ContainsAny(seg, ".=[]\"'") {
		return true
	}
	for _, r := range seg {
		if unicode.IsSpace(r) || !unicode.IsGraphic(r) {
			return true
		}
	}
	return false
}

// cliSetValueErrorCategory names a CLI assignment value failure. It is a fixed
// label so callers can report the failure without echoing the right-hand side,
// which may be a credential.
type cliSetValueErrorCategory string

const (
	cliSetValueErrMissingValue      cliSetValueErrorCategory = "missing value"
	cliSetValueErrNullValue         cliSetValueErrorCategory = "null is not a value"
	cliSetValueErrComment           cliSetValueErrorCategory = "comments are not allowed"
	cliSetValueErrMultipleDocuments cliSetValueErrorCategory = "multiple YAML documents"
	cliSetValueErrMalformedYAML     cliSetValueErrorCategory = "malformed YAML"
	cliSetValueErrUnknownKey        cliSetValueErrorCategory = "unknown config key"
	cliSetValueErrSchemaMismatch    cliSetValueErrorCategory = "value does not match the config schema"
	cliSetValueErrCredentialField   cliSetValueErrorCategory = "credential fields cannot be set from the CLI"
	cliSetValueErrValueTooComplex   cliSetValueErrorCategory = "value is too deeply nested or aliased"
)

// cliSetValueError reports a CLI assignment value that failed to decode. It
// carries only the rendered path and a fixed category: neither the raw YAML
// error text nor any decoded key or value is echoed.
type cliSetValueError struct {
	category cliSetValueErrorCategory
	path     string
}

func (e *cliSetValueError) Error() string {
	return "invalid set value for " + strconv.Quote(e.path) + ": " + string(e.category)
}

// cliSetPatch is one decoded CLI assignment. patch holds the typed config
// change; path is the rendered dotted path, kept for diagnostics without the
// value.
type cliSetPatch struct {
	patch configPatch
	path  string
}

// parseCLISet decodes one CLI assignment of the form path.to.key=value into a
// strict config patch. The right-hand side must be exactly one YAML document
// and is never environment-expanded: a literal ${VAR} stays literal. A
// declared credential field, direct or inherited through a YAML alias or merge
// key, is rejected before strict decoding. Failures report a fixed category
// and, when the path parsed, its rendered form; the right-hand side is never
// echoed. A path scanner failure is returned as is.
func parseCLISet(raw string) (cliSetPatch, error) {
	segs, rhs, err := parseCLISetPath(raw)
	if err != nil {
		return cliSetPatch{}, err
	}
	path := renderCLISetPath(segs)
	patch, category := decodeCLISetValue(segs, rhs)
	if category != "" {
		return cliSetPatch{}, &cliSetValueError{category: category, path: path}
	}
	return cliSetPatch{patch: patch, path: path}, nil
}

// decodeCLISetValue decodes rhs as one YAML value, wraps it under segs, and
// decodes the result through the same strict patch decoder as config files. It
// returns an empty category on success.
func decodeCLISetValue(segs []string, rhs string) (configPatch, cliSetValueErrorCategory) {
	if strings.TrimSpace(rhs) == "" {
		return configPatch{}, cliSetValueErrMissingValue
	}

	dec := yaml.NewDecoder(strings.NewReader(rhs))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		return configPatch{}, cliSetValueErrMalformedYAML
	}
	var extra yaml.Node
	switch err := dec.Decode(&extra); {
	case err == nil:
		return configPatch{}, cliSetValueErrMultipleDocuments
	case !errors.Is(err, io.EOF):
		return configPatch{}, cliSetValueErrMalformedYAML
	}

	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return configPatch{}, cliSetValueErrMissingValue
	}
	value := doc.Content[0]
	if cliSetNodeHasComment(&doc) {
		return configPatch{}, cliSetValueErrComment
	}

	// The credential scan runs before the null check so a declared credential
	// path is rejected for its presence alone, whatever the value.
	wrapped := wrapCLISetValue(segs, value)
	if category := scanCLISetCredentials(wrapped); category != "" {
		return configPatch{}, category
	}
	if value.Kind == yaml.ScalarNode && value.ShortTag() == "!!null" {
		return configPatch{}, cliSetValueErrNullValue
	}

	cleaned, err := yaml.Marshal(wrapped)
	if err != nil {
		return configPatch{}, cliSetValueErrMalformedYAML
	}
	var patch configPatch
	if err := decodeKnownConfigPatch(cleaned, &patch); err != nil {
		return configPatch{}, classifyCLISetDecodeError(err)
	}
	return patch, ""
}

// wrapCLISetValue nests value under segs as mapping keys with explicit string
// tags and double-quoted style, so the credential scan and the strict decode
// read every segment as the same literal key. The style is load-bearing for a
// `<<` segment: yaml.v3's encoder resolves a plain `<<` as !!merge, drops the
// explicit !!str tag, and re-parsing then merges the segment's mapping into its
// parent while the scan saw a literal field name.
func wrapCLISetValue(segs []string, value *yaml.Node) *yaml.Node {
	node := value
	for i := len(segs) - 1; i >= 0; i-- {
		key := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Value: segs[i]}
		node = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{key, node}}
	}
	return &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{node}}
}

// cliSetCredentialSchema is the config schema position of a declared
// credential. Only these positions are inspected: the walk never descends into
// free-form maps such as params, extra_params, or headers, so a payload key
// that happens to be named api_key is not treated as a schema key.
type cliSetCredentialSchema struct {
	// reject names leaf keys whose presence is rejected.
	reject []string
	// descend maps a key to the schema of its value.
	descend map[string]*cliSetCredentialSchema
	// anyKey is the schema applied to keys that descend does not name.
	anyKey *cliSetCredentialSchema
}

var (
	cliSetProviderSchema  = &cliSetCredentialSchema{reject: []string{"api_key"}}
	cliSetProvidersSchema = &cliSetCredentialSchema{anyKey: cliSetProviderSchema}
	cliSetSearchSchema    = &cliSetCredentialSchema{reject: []string{"kagi_api_key", "brave_api_key"}}
	cliSetRootSchema      = &cliSetCredentialSchema{descend: map[string]*cliSetCredentialSchema{
		"providers": cliSetProvidersSchema,
		"search":    cliSetSearchSchema,
	}}
)

const (
	// cliSetCredentialMaxDepth bounds recursion through nested mappings and
	// merge chains. Config schema positions sit far below it.
	cliSetCredentialMaxDepth = 64
	// cliSetCredentialMaxNodes is the traversal budget in units: one per
	// visited node and one per mapping pair. Alias fan-out and a large mapping
	// reused through aliases both stay bounded by it.
	cliSetCredentialMaxNodes = 10000
	// cliSetCredentialMaxAliasHops bounds alias-to-alias resolution.
	cliSetCredentialMaxAliasHops = 8
)

// cliSetCredentialScan walks a patch tree looking for declared credential
// fields. It tracks the mapping nodes on the current path so a recursive alias
// stops instead of looping, and spends a traversal budget on visited nodes and
// mapping pairs so alias fan-out terminates.
type cliSetCredentialScan struct {
	onPath map[*yaml.Node]bool
	remain int
}

// scanCLISetCredentials rejects a patch tree that assigns a declared credential
// field. It follows YAML aliases and `<<` merge keys, so a credential inherited
// from an anchored or merged mapping counts as present, and it inspects keys
// only: no value is ever read into the returned category.
func scanCLISetCredentials(root *yaml.Node) cliSetValueErrorCategory {
	s := &cliSetCredentialScan{onPath: map[*yaml.Node]bool{}, remain: cliSetCredentialMaxNodes}
	return s.scanValue(root, cliSetRootSchema, 0)
}

func (s *cliSetCredentialScan) scanValue(node *yaml.Node, schema *cliSetCredentialSchema, depth int) cliSetValueErrorCategory {
	node = resolveCLISetAlias(node)
	if node == nil || schema == nil {
		return ""
	}
	if depth > cliSetCredentialMaxDepth {
		return cliSetValueErrValueTooComplex
	}
	if !s.charge() {
		return cliSetValueErrValueTooComplex
	}
	if node.Kind == yaml.DocumentNode {
		for _, child := range node.Content {
			if category := s.scanValue(child, schema, depth+1); category != "" {
				return category
			}
		}
		return ""
	}
	if node.Kind != yaml.MappingNode {
		return ""
	}
	if s.onPath[node] {
		return ""
	}
	s.onPath[node] = true
	defer delete(s.onPath, node)
	for i := 0; i+1 < len(node.Content); i += 2 {
		// Charge pairs too, so a large mapping reused through aliases cannot
		// cost more work than the budget allows.
		if !s.charge() {
			return cliSetValueErrValueTooComplex
		}
		if category := s.scanPair(node.Content[i], node.Content[i+1], schema, depth+1); category != "" {
			return category
		}
	}
	return ""
}

// charge spends one unit of the traversal budget, reporting whether any is left.
func (s *cliSetCredentialScan) charge() bool {
	s.remain--
	return s.remain >= 0
}

func (s *cliSetCredentialScan) scanPair(keyNode, value *yaml.Node, schema *cliSetCredentialSchema, depth int) cliSetValueErrorCategory {
	key := resolveCLISetAlias(keyNode)
	if key == nil {
		return ""
	}
	if cliSetKeyIsMerge(key) {
		return s.scanMerge(value, schema, depth)
	}
	name, ok := cliSetKeyName(key)
	if !ok {
		return cliSetValueErrSchemaMismatch
	}
	for _, reject := range schema.reject {
		if name == reject {
			return cliSetValueErrCredentialField
		}
	}
	if sub, ok := schema.descend[name]; ok {
		return s.scanValue(value, sub, depth)
	}
	return s.scanValue(value, schema.anyKey, depth)
}

// cliSetKeyIsMerge reports whether key is a YAML merge key. yaml.v3 merges
// only a plain `<<` scalar, so a key that merely carries an explicit !!merge
// tag is a literal field name and is matched as such. A quoted "<<" is tagged
// !!str and is likewise literal, which strict decoding reports as unknown.
func cliSetKeyIsMerge(key *yaml.Node) bool {
	return key.Kind == yaml.ScalarNode && key.Value == "<<" &&
		(key.Tag == "" || key.Tag == "!" || key.Tag == "!!merge")
}

// cliSetKeyName returns the key string a strict decode reads. A tagged key such
// as `!!binary YXBpX2tleQ==` is matched as the decoded `api_key` the decoder
// sees, not its base64 spelling. An undecodable key fails the strict decode
// too, so it is reported as a schema mismatch.
func cliSetKeyName(key *yaml.Node) (string, bool) {
	if key.Tag != "!!binary" {
		return key.Value, true
	}
	var name string
	if err := key.Decode(&name); err != nil {
		return "", false
	}
	return name, true
}

// scanMerge walks the mappings inherited through a `<<` key, which may be one
// mapping or a sequence of them.
func (s *cliSetCredentialScan) scanMerge(node *yaml.Node, schema *cliSetCredentialSchema, depth int) cliSetValueErrorCategory {
	node = resolveCLISetAlias(node)
	if node == nil {
		return ""
	}
	if node.Kind == yaml.SequenceNode {
		for _, child := range node.Content {
			if category := s.scanValue(child, schema, depth+1); category != "" {
				return category
			}
		}
		return ""
	}
	return s.scanValue(node, schema, depth)
}

// resolveCLISetAlias follows an alias node to its anchor target. An alias can
// only point at a node parsed earlier, so the hop bound is defensive.
func resolveCLISetAlias(node *yaml.Node) *yaml.Node {
	for i := 0; node != nil && node.Kind == yaml.AliasNode && i < cliSetCredentialMaxAliasHops; i++ {
		node = node.Alias
	}
	return node
}

func cliSetNodeHasComment(node *yaml.Node) bool {
	if node.HeadComment != "" || node.LineComment != "" || node.FootComment != "" {
		return true
	}
	for _, child := range node.Content {
		if cliSetNodeHasComment(child) {
			return true
		}
	}
	return false
}

// classifyCLISetDecodeError maps a strict decoder failure to a fixed category.
// yaml.v3 reports unknown struct fields only as TypeError message text, so that
// text is the sole signal; a wording change falls back to the safe schema
// category instead of leaking the decoder error.
func classifyCLISetDecodeError(err error) cliSetValueErrorCategory {
	var typeErr *yaml.TypeError
	if errors.As(err, &typeErr) {
		for _, msg := range typeErr.Errors {
			if strings.Contains(msg, "not found in type") {
				return cliSetValueErrUnknownKey
			}
		}
	}
	return cliSetValueErrSchemaMismatch
}
