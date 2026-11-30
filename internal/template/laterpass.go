package template

import (
	"strings"
	"text/template"
	"text/template/parse"
)

const (
	leftDelim        = "{{"
	rightDelim       = "}}"
	escapedLeftDelim = `{{"{{"}}`
)

// parseLaterPass parses the content of a recursive pass. Actions other than
// plain calls to LaterPassFuncs and escaped delimiters are kept as text.
func (t *Templator) parseLaterPass(name, tmplContent string) (*template.Template, error) {
	return t.laterTemplate.New(name).Parse(t.literalizeLaterPass(tmplContent))
}

func (t *Templator) literalizeLaterPass(input string) string {
	var out strings.Builder

	pos := 0
	for {
		open := strings.Index(input[pos:], leftDelim)
		if open < 0 {
			out.WriteString(input[pos:])
			break
		}
		open += pos
		out.WriteString(input[pos:open])

		end := actionEnd(input, open+len(leftDelim))
		if end >= 0 && t.isLaterPassAction(input[open:end]) {
			out.WriteString(input[open:end])
			pos = end
			continue
		}

		out.WriteString(escapedLeftDelim)
		pos = open + len(leftDelim)
	}

	return out.String()
}

// actionEnd returns the index just past the delimiter closing the action whose
// body starts at pos, or -1 if the action is not closed.
func actionEnd(input string, pos int) int {
	for pos < len(input) {
		switch input[pos] {
		case '"', '\'':
			closing := quotedEnd(input, pos)
			if closing < 0 {
				return -1
			}
			pos = closing
		case '`':
			closing := strings.IndexByte(input[pos+1:], '`')
			if closing < 0 {
				return -1
			}
			pos += closing + 2 //nolint:mnd
		default:
			if strings.HasPrefix(input[pos:], rightDelim) {
				return pos + len(rightDelim)
			}
			if strings.HasPrefix(input[pos:], leftDelim) {
				return -1
			}
			pos++
		}
	}

	return -1
}

// quotedEnd returns the index just past the quote closing the interpreted
// string or character constant that starts at pos, or -1 if it is not closed.
func quotedEnd(input string, pos int) int {
	quote := input[pos]
	for i := pos + 1; i < len(input); i++ {
		switch input[i] {
		case '\\':
			i++
		case '\n':
			return -1
		case quote:
			return i + 1
		}
	}

	return -1
}

func (t *Templator) isLaterPassAction(action string) bool {
	trees, err := parse.Parse("action", action, "", "", t.laterFuncs)
	if err != nil || len(trees) != 1 {
		return false
	}

	tree := trees["action"]
	if tree == nil || tree.Root == nil || len(tree.Root.Nodes) != 1 {
		return false
	}

	node, ok := tree.Root.Nodes[0].(*parse.ActionNode)
	if !ok || node.Pipe == nil || len(node.Pipe.Decl) != 0 || len(node.Pipe.Cmds) != 1 {
		return false
	}

	args := node.Pipe.Cmds[0].Args
	if len(args) == 1 {
		if str, ok := args[0].(*parse.StringNode); ok {
			return str.Text == leftDelim || str.Text == rightDelim
		}
	}

	return t.isLaterPassCall(args)
}

func (t *Templator) isLaterPassCall(args []parse.Node) bool {
	// A field chain on an allowed niladic call, e.g. {{ late.Field }}.
	callee := args[0]
	if chain, ok := callee.(*parse.ChainNode); ok && len(args) == 1 {
		callee = chain.Node
	}

	ident, ok := callee.(*parse.IdentifierNode)
	if !ok {
		return false
	}
	if _, ok := t.laterFuncs[ident.Ident]; !ok {
		return false
	}

	for _, arg := range args[1:] {
		if !isPlainArg(arg) {
			return false
		}
	}

	return true
}

func isPlainArg(arg parse.Node) bool {
	switch arg.(type) {
	case *parse.FieldNode, *parse.VariableNode, *parse.DotNode,
		*parse.StringNode, *parse.NumberNode, *parse.BoolNode, *parse.NilNode:
		return true
	default:
		return false
	}
}
