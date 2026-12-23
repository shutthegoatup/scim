package filter

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"strings"
	"unicode/utf8"
)

// SyntaxError reports where and why a filter or path could not be parsed.
type SyntaxError struct {
	// Offset is the position in the input, in bytes, at which the problem starts.
	Offset int
	// Message says what is wrong.
	Message string
}

func (e *SyntaxError) Error() string {
	return fmt.Sprintf("%s at offset %d", e.Message, e.Offset)
}

// Parse parses a filter. Attribute names keep the letter case they were written in;
// operators may be written in any. Errors are of type [*SyntaxError].
//
// A value that is not JSON, such as Employee in userType eq Employee, is taken as a string
// that ends at the next space or bracket, since some providers do not quote strings.
func Parse(s string) (Expr, error) {
	p, err := newParser(s)
	if err != nil {
		return nil, err
	}
	e, err := p.or(false)
	if err != nil {
		return nil, err
	}
	if err := p.expect(end); err != nil {
		return nil, err
	}
	return e, nil
}

// ParsePath parses the path of a PATCH operation. Errors are of type [*SyntaxError].
func ParsePath(s string) (Path, error) {
	p, err := newParser(s)
	if err != nil {
		return Path{}, err
	}
	path, err := p.path()
	if err != nil {
		return Path{}, err
	}
	if err := p.expect(end); err != nil {
		return Path{}, err
	}
	return path, nil
}

// ParsePaths parses paths separated by commas, as in the attributes parameter of a query.
// Empty items are left out. Errors are of type [*SyntaxError].
func ParsePaths(s string) ([]Path, error) {
	p, err := newParser(s)
	if err != nil {
		return nil, err
	}
	var paths []Path
	for {
		if p.tok.kind != comma && p.tok.kind != end {
			path, err := p.path()
			if err != nil {
				return nil, err
			}
			paths = append(paths, path)
		}
		if p.tok.kind == end {
			return paths, nil
		}
		if err := p.expect(comma); err != nil {
			return nil, err
		}
	}
}

type kind int

const (
	end kind = iota
	word
	quoted
	openParen
	closeParen
	openBracket
	closeBracket
	comma
)

func (k kind) String() string {
	switch k {
	case word:
		return "a name"
	case quoted:
		return "a string"
	case openParen:
		return `"("`
	case closeParen:
		return `")"`
	case openBracket:
		return `"["`
	case closeBracket:
		return `"]"`
	case comma:
		return `","`
	default:
		return "the end"
	}
}

type token struct {
	kind   kind
	offset int
	// text is a word as written, or a string with its quotes and escapes resolved.
	text string
}

// parser is a recursive-descent parser with one token of lookahead.
type parser struct {
	in    string
	pos   int // the end of tok
	tok   token
	depth int
}

func newParser(s string) (*parser, error) {
	if len(s) > MaxLength {
		return nil, &SyntaxError{MaxLength, fmt.Sprintf("longer than %d bytes", MaxLength)}
	}
	if !utf8.ValidString(s) {
		return nil, &SyntaxError{0, "invalid UTF-8"}
	}
	if i := strings.IndexByte(s, 0); i >= 0 {
		return nil, &SyntaxError{i, "the character NUL"}
	}
	p := &parser{in: s}
	return p, p.next()
}

func (p *parser) errorf(format string, args ...any) error {
	return &SyntaxError{p.tok.offset, fmt.Sprintf(format, args...)}
}

const space = " \t\r\n"

// next reads the token after the current one.
func (p *parser) next() error {
	rest := strings.TrimLeft(p.in[p.pos:], space)
	start := len(p.in) - len(rest)
	p.tok = token{offset: start}
	if rest == "" {
		p.pos = start
		return nil
	}
	n := 1
	switch rest[0] {
	case '(':
		p.tok.kind = openParen
	case ')':
		p.tok.kind = closeParen
	case '[':
		p.tok.kind = openBracket
	case ']':
		p.tok.kind = closeBracket
	case ',':
		p.tok.kind = comma
	case '"':
		n = quotedLen(rest)
		text, err := jsontext.AppendUnquote(nil, rest[:n])
		if err != nil {
			return p.errorf("malformed string")
		}
		// JSON has it, but databases do not.
		if bytes.IndexByte(text, 0) >= 0 {
			return p.errorf("a string with the character NUL")
		}
		p.tok.kind, p.tok.text = quoted, string(text)
	default:
		n = strings.IndexAny(rest, space+`()[],"`)
		if n < 0 {
			n = len(rest)
		}
		p.tok.kind, p.tok.text = word, rest[:n]
	}
	p.pos = start + n
	return nil
}

// quotedLen returns the length of the JSON string s starts with, or of all of s if the
// string does not end.
func quotedLen(s string) int {
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			return i + 1
		}
	}
	return len(s)
}

// expect moves past the current token, which must be of kind k.
func (p *parser) expect(k kind) error {
	if p.tok.kind != k {
		return p.unexpected(k.String())
	}
	return p.next()
}

func (p *parser) unexpected(want string) error {
	got := p.tok.kind.String()
	if p.tok.text != "" {
		got = literal(p.tok.text)
	}
	return p.errorf("expected %s, found %s", want, got)
}

func (p *parser) keyword(s string) bool {
	return p.tok.kind == word && strings.EqualFold(p.tok.text, s)
}

func (p *parser) or(inValuePath bool) (Expr, error) {
	return p.list("or", func(terms []Expr) Expr { return Or(terms) }, func() (Expr, error) {
		return p.list("and", func(terms []Expr) Expr { return And(terms) }, func() (Expr, error) {
			return p.term(inValuePath)
		})
	})
}

// list parses terms joined by a keyword. A single term is returned as it is.
func (p *parser) list(sep string, node func([]Expr) Expr, term func() (Expr, error)) (Expr, error) {
	first, err := term()
	if err != nil {
		return nil, err
	}
	terms := []Expr{first}
	for p.keyword(sep) {
		if err := p.next(); err != nil {
			return nil, err
		}
		t, err := term()
		if err != nil {
			return nil, err
		}
		terms = append(terms, t)
	}
	if len(terms) == 1 {
		return first, nil
	}
	return node(terms), nil
}

func (p *parser) term(inValuePath bool) (Expr, error) {
	if p.tok.kind == openParen {
		return p.nested(closeParen, inValuePath)
	}
	// An attribute may be called "not", so only a bracket after it makes it the operator.
	if p.keyword("not") && strings.HasPrefix(strings.TrimLeft(p.in[p.pos:], space), "(") {
		if err := p.next(); err != nil {
			return nil, err
		}
		e, err := p.nested(closeParen, inValuePath)
		if err != nil {
			return nil, err
		}
		return Not{e}, nil
	}

	attr, err := p.attr()
	if err != nil {
		return nil, err
	}
	if p.tok.kind != openBracket {
		return p.comparison(attr)
	}
	if inValuePath {
		return nil, p.errorf("a value path cannot contain another")
	}
	if attr.Sub != "" {
		return nil, p.errorf("a sub-attribute cannot be filtered")
	}
	e, err := p.nested(closeBracket, true)
	if err != nil {
		return nil, err
	}
	sub, err := p.subAttr()
	if err != nil {
		return nil, err
	}
	if sub != "" {
		c, err := p.comparison(Attr{Name: sub})
		if err != nil {
			return nil, err
		}
		if and, ok := e.(And); ok {
			e = append(and, c)
		} else {
			e = And{e, c}
		}
	}
	return ValuePath{attr, e}, nil
}

// nested parses the filter between the current bracket and the closing one.
func (p *parser) nested(closing kind, inValuePath bool) (Expr, error) {
	if p.depth == MaxDepth {
		return nil, p.errorf("nested more than %d deep", MaxDepth)
	}
	p.depth++
	defer func() { p.depth-- }()
	if err := p.next(); err != nil {
		return nil, err
	}
	e, err := p.or(inValuePath)
	if err != nil {
		return nil, err
	}
	return e, p.expect(closing)
}

// comparison parses what follows attr: "pr", or an operator and a value.
func (p *parser) comparison(attr Attr) (Expr, error) {
	if p.keyword("pr") {
		return Present{attr}, p.next()
	}
	if p.tok.kind != word {
		return nil, p.unexpected("an operator")
	}
	op := Op(strings.ToLower(p.tok.text))
	switch op {
	case Equal, NotEqual, Contains, StartsWith, EndsWith, Greater, GreaterOrEqual, Less, LessOrEqual:
	default:
		return nil, p.errorf("the operator %s is not supported", literal(p.tok.text))
	}
	if err := p.next(); err != nil {
		return nil, err
	}
	c := Compare{Attr: attr, Op: op}
	switch p.tok.kind {
	case quoted:
		c.Value = p.tok.text
	case word:
		if p.tok.text[0] == '\'' {
			return nil, p.errorf("strings are written in double quotes")
		}
		c.Value = unquoted(p.tok.text)
	default:
		return nil, p.unexpected("a value")
	}
	return c, p.next()
}

func unquoted(s string) any {
	switch s {
	case "true":
		return true
	case "false":
		return false
	case "null":
		return nil
	}
	if v := jsontext.Value(s); v.Kind() == jsontext.KindNumber && v.IsValid() {
		return json.Number(s)
	}
	return s
}

func (p *parser) path() (Path, error) {
	attr, err := p.attr()
	if err != nil {
		return Path{}, err
	}
	path := Path{Attr: attr}
	if p.tok.kind != openBracket {
		return path, nil
	}
	if attr.Sub != "" {
		return Path{}, p.errorf("a sub-attribute cannot be filtered")
	}
	if path.Filter, err = p.nested(closeBracket, true); err != nil {
		return Path{}, err
	}
	path.Sub, err = p.subAttr()
	return path, err
}

func (p *parser) attr() (Attr, error) {
	if p.tok.kind != word {
		return Attr{}, p.unexpected("an attribute")
	}
	a, ok := parseAttr(p.tok.text)
	if !ok {
		return Attr{}, p.errorf("%s is not an attribute's name", literal(p.tok.text))
	}
	return a, p.next()
}

// subAttr parses the .name that may follow a value path's closing bracket.
func (p *parser) subAttr() (string, error) {
	if p.tok.kind != word || p.tok.text[0] != '.' {
		return "", nil
	}
	name := p.tok.text[1:]
	if !isName(name) {
		return "", p.errorf("%s is not a sub-attribute's name", literal(name))
	}
	return name, p.next()
}

// parseAttr splits [URN ":"] name ["." sub] at the last colon. Some providers separate the
// URN with a dot instead. In urn:example:2.0:User.manager.value the three parts after the
// last colon give that away; urn:example:2.0:User.manager is ambiguous without the schemas,
// and is left to those who have them.
func parseAttr(s string) (Attr, bool) {
	var a Attr
	rest := s
	if i := strings.LastIndexByte(s, ':'); i >= 0 {
		a.Schema, rest = s[:i], s[i+1:]
		if a.Schema == "" {
			return Attr{}, false
		}
		if first, others, _ := strings.Cut(rest, "."); strings.Contains(others, ".") {
			a.Schema += ":" + first
			rest = others
		}
	}
	name, sub, hasSub := strings.Cut(rest, ".")
	if !isName(name) || hasSub && !isName(sub) {
		return Attr{}, false
	}
	a.Name, a.Sub = name, sub
	return a, true
}

// isName follows the RFC's ATTRNAME, and allows the "$" that starts "$ref".
func isName(s string) bool {
	for i, c := range []byte(strings.TrimPrefix(s, "$")) {
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z':
		case i > 0 && ('0' <= c && c <= '9' || c == '-' || c == '_'):
		default:
			return false
		}
	}
	return s != "" && s != "$"
}
