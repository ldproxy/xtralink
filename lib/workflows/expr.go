package workflows

import (
	"fmt"
	"strings"
)

// The expression language inside ${...}: dotted paths, quoted strings,
// true/false/null, !x, a ?? b, c ? a : b and parentheses. Comparisons and
// arithmetic are deliberately absent - a decision that needs them belongs
// in an action such as semver:compare, whose outputs an expression then
// only has to pick between.
//
// Grammar, loosest binding first:
//
//	conditional := coalesce ( "?" conditional ":" conditional )?
//	coalesce    := unary ( "??" unary )*
//	unary       := "!" unary | primary
//	primary     := path | string | "true" | "false" | "null" | "(" conditional ")"

type expr interface {
	// eval computes the expression's value. missingIsNull says whether the
	// expression stands where a missing key reads as null - a condition, or
	// the left of ?? - rather than being the config typo it is anywhere
	// else.
	eval(vars map[string]any, missingIsNull bool) (any, error)
}

type literal struct{ value any }

type path struct{ segments []string }

type not struct{ operand expr }

type coalesce struct{ left, right expr }

type conditional struct{ condition, then, otherwise expr }

func (l literal) eval(map[string]any, bool) (any, error) { return l.value, nil }

func (p path) eval(vars map[string]any, missingIsNull bool) (any, error) {
	var current any = vars
	for i, segment := range p.segments {
		object, ok := current.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("cannot resolve %q: %q is not an object", p, strings.Join(p.segments[:i], "."))
		}
		value, ok := object[segment]
		if !ok {
			if missingIsNull {
				return nil, nil
			}
			return nil, fmt.Errorf("cannot resolve %q: no such key %q", p, segment)
		}
		current = value
	}
	return current, nil
}

func (p path) String() string { return strings.Join(p.segments, ".") }

func (n not) eval(vars map[string]any, _ bool) (any, error) {
	value, err := evalCondition(n.operand, vars)
	if err != nil {
		return nil, err
	}
	return !value, nil
}

func (c coalesce) eval(vars map[string]any, missingIsNull bool) (any, error) {
	left, err := c.left.eval(vars, true)
	if err != nil || left != nil {
		return left, err
	}
	return c.right.eval(vars, missingIsNull)
}

func (c conditional) eval(vars map[string]any, missingIsNull bool) (any, error) {
	condition, err := evalCondition(c.condition, vars)
	if err != nil {
		return nil, err
	}
	if condition {
		return c.then.eval(vars, missingIsNull)
	}
	return c.otherwise.eval(vars, missingIsNull)
}

// evalCondition is strict about type: a condition is true, false or null,
// and null counts as false. Anything else - the string "false" in
// particular - is far more likely a mistake than an intent, so it is an
// error rather than a guess at truthiness.
func evalCondition(e expr, vars map[string]any) (bool, error) {
	value, err := e.eval(vars, true)
	if err != nil {
		return false, err
	}
	switch v := value.(type) {
	case nil:
		return false, nil
	case bool:
		return v, nil
	default:
		return false, fmt.Errorf("a condition must be true, false or null, got %T %#v", value, value)
	}
}

// visitPaths calls visit for every path in e, for the load-time check that
// outputs.<id> names an earlier step.
func visitPaths(e expr, visit func(path)) {
	switch node := e.(type) {
	case path:
		visit(node)
	case not:
		visitPaths(node.operand, visit)
	case coalesce:
		visitPaths(node.left, visit)
		visitPaths(node.right, visit)
	case conditional:
		visitPaths(node.condition, visit)
		visitPaths(node.then, visit)
		visitPaths(node.otherwise, visit)
	}
}

type tokenKind int

const (
	tokenEnd tokenKind = iota
	tokenPath
	tokenString
	tokenTrue
	tokenFalse
	tokenNull
	tokenNot
	tokenCoalesce
	tokenQuestion
	tokenColon
	tokenOpen
	tokenClose
)

type token struct {
	kind  tokenKind
	text  string // the path, or a string literal's unquoted value
	start int
}

// tokenize reads the tokens of one placeholder's expression, starting at
// src[start] - just past the "${" - and stopping at the first "}" outside a
// quoted string. It returns the tokens, terminated by a tokenEnd, and the
// index just past that "}". Finding the end of a placeholder this way,
// rather than by searching for "}", is what lets a string like '}' appear
// inside one.
func tokenize(src string, start int) ([]token, int, error) {
	var tokens []token
	i := start
	for i < len(src) {
		c := src[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c == '}':
			return append(tokens, token{kind: tokenEnd, start: i}), i + 1, nil
		case c == '\'' || c == '"':
			value, next, err := scanString(src, i)
			if err != nil {
				return nil, 0, err
			}
			tokens = append(tokens, token{kind: tokenString, text: value, start: i})
			i = next
		case c == '?' && i+1 < len(src) && src[i+1] == '?':
			tokens = append(tokens, token{kind: tokenCoalesce, start: i})
			i += 2
		case strings.IndexByte("!?:()", c) >= 0:
			tokens = append(tokens, token{kind: punctuation[c], start: i})
			i++
		case isPathChar(c):
			end := i
			for end < len(src) && (isPathChar(src[end]) || src[end] == '.') {
				end++
			}
			word, err := pathOrKeyword(src[i:end], i)
			if err != nil {
				return nil, 0, err
			}
			tokens = append(tokens, word)
			i = end
		default:
			return nil, 0, fmt.Errorf("unexpected %q at position %d", c, i)
		}
	}
	return nil, 0, fmt.Errorf("unterminated placeholder starting at position %d", start-2)
}

var punctuation = map[byte]tokenKind{'!': tokenNot, '?': tokenQuestion, ':': tokenColon, '(': tokenOpen, ')': tokenClose}

var keywords = map[string]tokenKind{"true": tokenTrue, "false": tokenFalse, "null": tokenNull}

func isPathChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-'
}

func pathOrKeyword(word string, start int) (token, error) {
	if kind, ok := keywords[word]; ok {
		return token{kind: kind, start: start}, nil
	}
	for _, segment := range strings.Split(word, ".") {
		if segment == "" {
			return token{}, fmt.Errorf("invalid path %q at position %d", word, start)
		}
	}
	return token{kind: tokenPath, text: word, start: start}, nil
}

// scanString reads the quoted string starting at src[start]. A backslash
// escapes the closing quote and itself; before any other character it is
// just a backslash, so a Windows path or a regex survives unescaped.
func scanString(src string, start int) (string, int, error) {
	quote := src[start]
	var value strings.Builder
	for i := start + 1; i < len(src); i++ {
		c := src[i]
		switch {
		case c == quote:
			return value.String(), i + 1, nil
		case c == '\\' && i+1 < len(src) && (src[i+1] == quote || src[i+1] == '\\'):
			value.WriteByte(src[i+1])
			i++
		default:
			value.WriteByte(c)
		}
	}
	return "", 0, fmt.Errorf("unterminated string starting at position %d", start)
}

type parser struct {
	tokens []token
	next   int
}

// parseExpression parses one placeholder's tokens, as tokenize returned
// them, into an expression tree.
func parseExpression(tokens []token) (expr, error) {
	p := &parser{tokens: tokens}
	if p.peek().kind == tokenEnd {
		return nil, fmt.Errorf("empty placeholder")
	}
	e, err := p.conditional()
	if err != nil {
		return nil, err
	}
	if t := p.peek(); t.kind != tokenEnd {
		return nil, fmt.Errorf("unexpected %s at position %d", describeToken(t), t.start)
	}
	return e, nil
}

func (p *parser) peek() token { return p.tokens[p.next] }

func (p *parser) take() token {
	t := p.tokens[p.next]
	if t.kind != tokenEnd {
		p.next++
	}
	return t
}

func (p *parser) conditional() (expr, error) {
	condition, err := p.coalesce()
	if err != nil || p.peek().kind != tokenQuestion {
		return condition, err
	}
	p.take()
	then, err := p.conditional()
	if err != nil {
		return nil, err
	}
	if t := p.take(); t.kind != tokenColon {
		return nil, fmt.Errorf("expected \":\" at position %d, got %s", t.start, describeToken(t))
	}
	otherwise, err := p.conditional()
	if err != nil {
		return nil, err
	}
	return conditional{condition: condition, then: then, otherwise: otherwise}, nil
}

func (p *parser) coalesce() (expr, error) {
	left, err := p.unary()
	if err != nil {
		return nil, err
	}
	for p.peek().kind == tokenCoalesce {
		p.take()
		right, err := p.unary()
		if err != nil {
			return nil, err
		}
		left = coalesce{left: left, right: right}
	}
	return left, nil
}

func (p *parser) unary() (expr, error) {
	if p.peek().kind != tokenNot {
		return p.primary()
	}
	p.take()
	operand, err := p.unary()
	if err != nil {
		return nil, err
	}
	return not{operand: operand}, nil
}

func (p *parser) primary() (expr, error) {
	t := p.take()
	switch t.kind {
	case tokenPath:
		return path{segments: strings.Split(t.text, ".")}, nil
	case tokenString:
		return literal{value: t.text}, nil
	case tokenTrue:
		return literal{value: true}, nil
	case tokenFalse:
		return literal{value: false}, nil
	case tokenNull:
		return literal{value: nil}, nil
	case tokenOpen:
		inner, err := p.conditional()
		if err != nil {
			return nil, err
		}
		if closing := p.take(); closing.kind != tokenClose {
			return nil, fmt.Errorf("expected \")\" at position %d, got %s", closing.start, describeToken(closing))
		}
		return inner, nil
	default:
		return nil, fmt.Errorf("expected a value at position %d, got %s", t.start, describeToken(t))
	}
}

func describeToken(t token) string {
	switch t.kind {
	case tokenEnd:
		return "end of placeholder"
	case tokenPath:
		return fmt.Sprintf("path %q", t.text)
	case tokenString:
		return fmt.Sprintf("string %q", t.text)
	case tokenTrue:
		return "true"
	case tokenFalse:
		return "false"
	case tokenNull:
		return "null"
	case tokenNot:
		return `"!"`
	case tokenCoalesce:
		return `"??"`
	case tokenQuestion:
		return `"?"`
	case tokenColon:
		return `":"`
	case tokenOpen:
		return `"("`
	default:
		return `")"`
	}
}
