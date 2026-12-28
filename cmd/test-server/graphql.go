package main

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
)

type object = map[string]any

// field is one requested field with its arguments and nested fields.
type field struct {
	name   string
	args   map[string]any
	fields []field
}

var tokenPattern = regexp.MustCompile(`\$?[A-Za-z_][A-Za-z0-9_]*|[0-9]+|[^\s,]`)

type parser struct {
	tokens []string
	vars   map[string]any
}

// parseOperation reads a query or mutation with one root field. It supports
// only what the connector uses: no aliases, fragments, or directives.
func parseOperation(query string, vars map[string]any) (field, error) {
	p := &parser{tokens: tokenPattern.FindAllString(query, -1), vars: vars}
	for p.peek() != "{" {
		if p.next() == "" {
			return field{}, errors.New("operation has no selection")
		}
	}
	fields, err := p.selection()
	if err != nil {
		return field{}, err
	}
	if len(fields) != 1 || p.peek() != "" {
		return field{}, errors.New("expected one root field")
	}
	return fields[0], nil
}

func (p *parser) peek() string {
	if len(p.tokens) == 0 {
		return ""
	}
	return p.tokens[0]
}

func (p *parser) next() string {
	t := p.peek()
	if t != "" {
		p.tokens = p.tokens[1:]
	}
	return t
}

func (p *parser) selection() ([]field, error) {
	p.next()
	var fields []field
	for p.peek() != "}" {
		f := field{name: p.next(), args: map[string]any{}}
		if f.name == "" {
			return nil, errors.New("selection is not closed")
		}
		if p.peek() == "(" {
			if err := p.arguments(f.args); err != nil {
				return nil, err
			}
		}
		if p.peek() == "{" {
			nested, err := p.selection()
			if err != nil {
				return nil, err
			}
			f.fields = nested
		}
		fields = append(fields, f)
	}
	p.next()
	if len(fields) == 0 {
		return nil, errors.New("selection is empty")
	}
	return fields, nil
}

func (p *parser) arguments(args map[string]any) error {
	p.next()
	for p.peek() != ")" {
		name, colon, value := p.next(), p.next(), p.next()
		if colon != ":" || value == "" {
			return fmt.Errorf("invalid argument %q", name)
		}
		if value[0] == '$' {
			args[name] = p.vars[value[1:]]
			continue
		}
		n, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return fmt.Errorf("unsupported value %q for argument %q", value, name)
		}
		args[name] = n
	}
	p.next()
	return nil
}

// selectFields returns only the requested fields and rejects unknown ones, so
// a query that forgets a field fails here as it does in Wiz.
func selectFields(value any, f field) (any, error) {
	switch v := value.(type) {
	case object:
		if v == nil {
			return nil, nil
		}
		if len(f.fields) == 0 {
			return nil, fmt.Errorf("field %q needs a selection", f.name)
		}
		out := make(object, len(f.fields))
		for _, nested := range f.fields {
			child, ok := v[nested.name]
			if !ok {
				return nil, fmt.Errorf("unknown field %q in %q", nested.name, f.name)
			}
			selected, err := selectFields(child, nested)
			if err != nil {
				return nil, err
			}
			out[nested.name] = selected
		}
		return out, nil
	case []object:
		if v == nil {
			return nil, nil
		}
		out := make([]any, 0, len(v))
		for _, item := range v {
			selected, err := selectFields(item, f)
			if err != nil {
				return nil, err
			}
			out = append(out, selected)
		}
		return out, nil
	default:
		return value, nil
	}
}
