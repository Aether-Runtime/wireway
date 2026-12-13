package render

import (
	"fmt"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

type quoteMode byte

const (
	unquoted quoteMode = iota
	doubleQuoted
	forbidden
)

type sourceModes []quoteMode

func (m sourceModes) mark(node syntax.Node, mode quoteMode) {
	start, end := int(node.Pos().Offset()), int(node.End().Offset())
	for i := start; i < end && i < len(m); i++ {
		m[i] = mode
	}
}

func (m sourceModes) visit(node syntax.Node) bool {
	switch part := node.(type) {
	case *syntax.SglQuoted, *syntax.Comment, *syntax.ArithmExp:
		m.mark(node, forbidden)
		return false
	case *syntax.DblQuoted:
		m.mark(node, doubleQuoted)
	case *syntax.CmdSubst:
		if part.Backquotes {
			m.mark(node, forbidden)
			return false
		}
		m.mark(node, unquoted)
	case *syntax.Redirect:
		if part.Hdoc != nil {
			m.mark(part.Hdoc, forbidden)
			m.mark(part.Word, forbidden)
			return false
		}
	}
	return true
}

func contexts(src string) (sourceModes, error) {
	parser := syntax.NewParser(syntax.Variant(syntax.LangPOSIX), syntax.KeepComments(true))
	tree, err := parser.Parse(strings.NewReader(src), "")
	if err != nil {
		return nil, err
	}
	modes := make(sourceModes, len(src))
	syntax.Walk(tree, modes.visit)
	for _, span := range placeholder.FindAllStringIndex(src, -1) {
		start := span[0]
		if modes[start] == forbidden || (start > 0 && src[start-1] == '\\') {
			return nil, ErrBadQuote
		}
	}
	return modes, nil
}

func Validate(s string) error {
	_, err := contexts(s)
	return err
}

func (c Context) Shell(s string) (string, []string, error) {
	modes, err := contexts(s)
	if err != nil {
		return "", nil, err
	}
	var b strings.Builder
	var env []string
	prev := 0
	for _, pair := range placeholder.FindAllStringIndex(s, -1) {
		start, end := pair[0], pair[1]
		b.WriteString(s[prev:start])
		v, err := c.value(s[start:end])
		if err != nil {
			return "", nil, err
		}
		if modes[start] == doubleQuoted {
			key := fmt.Sprintf("WIREWAY_P_%d", len(env)+1)
			env = append(env, key+"="+v)
			b.WriteString("${" + key + "}")
		} else {
			b.WriteString(Quote(v))
		}
		prev = end
	}
	b.WriteString(s[prev:])
	return b.String(), env, nil
}
