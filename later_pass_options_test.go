package easytemplate_test

import (
	"context"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/speakeasy-api/easytemplate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEngine_WithFileScriptsOnly(t *testing.T) {
	const script = "```sjs\nrender(String(1 + 1));\nsjs```"

	files := fstest.MapFS{
		"first.stmpl": {Data: []byte("a " + script + " b")},
		"later.stmpl": {Data: []byte("{{- recurse 1 -}}\n{{\"```\"}}{{\"sjs\"}}\nrender(String(1 + 1));\n{{\"sjs\"}}{{\"```\"}}")},
	}

	tests := []struct {
		name       string
		opts       []easytemplate.Opt
		wantFirst  string
		wantLater  string
		wantString string
	}{
		{
			name:       "default evaluates scripts everywhere",
			wantFirst:  "a 2 b",
			wantLater:  "2",
			wantString: "2",
		},
		{
			name:       "option limits scripts to the first pass of file templates",
			opts:       []easytemplate.Opt{easytemplate.WithFileScriptsOnly()},
			wantFirst:  "a 2 b",
			wantLater:  script,
			wantString: script,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := append([]easytemplate.Opt{easytemplate.WithReadFileSystem(files)}, tt.opts...)
			e := easytemplate.New(opts...)
			require.NoError(t, e.Init(context.Background(), nil))

			first, err := e.TemplateString(context.Background(), "first.stmpl", nil)
			require.NoError(t, err)
			assert.Equal(t, tt.wantFirst, first)

			later, err := e.TemplateString(context.Background(), "later.stmpl", nil)
			require.NoError(t, err)
			assert.Equal(t, tt.wantLater, later)

			fromString, err := e.TemplateStringInput(context.Background(), "input", script, nil)
			require.NoError(t, err)
			assert.Equal(t, tt.wantString, fromString)
		})
	}
}

func TestEngine_WithLaterPassFuncs(t *testing.T) {
	files := fstest.MapFS{
		"allowed.stmpl": {Data: []byte("{{- recurse 1 -}}\n{{\"{{\"}} late 2 {{\"}}\"}}")},
		"other.stmpl":   {Data: []byte("{{- recurse 1 -}}\n{{\"{{\"}} early 2 {{\"}}\"}}")},
		"first.stmpl":   {Data: []byte("{{ early 2 }}")},
	}
	funcs := map[string]any{
		"late":  func(i int) int { return i * 2 },
		"early": func(i int) int { return i * 3 },
	}

	t.Run("default allows every function on later passes", func(t *testing.T) {
		e := easytemplate.New(easytemplate.WithReadFileSystem(files), easytemplate.WithTemplateFuncs(funcs))
		require.NoError(t, e.Init(context.Background(), nil))

		out, err := e.TemplateString(context.Background(), "other.stmpl", nil)
		require.NoError(t, err)
		assert.Equal(t, "6", out)
	})

	t.Run("option limits later passes to the listed functions", func(t *testing.T) {
		e := easytemplate.New(
			easytemplate.WithReadFileSystem(files),
			easytemplate.WithTemplateFuncs(funcs),
			easytemplate.WithLaterPassFuncs("late"),
		)
		require.NoError(t, e.Init(context.Background(), nil))

		out, err := e.TemplateString(context.Background(), "allowed.stmpl", nil)
		require.NoError(t, err)
		assert.Equal(t, "4", out)

		out, err = e.TemplateString(context.Background(), "first.stmpl", nil)
		require.NoError(t, err)
		assert.Equal(t, "6", out)

		out, err = e.TemplateString(context.Background(), "other.stmpl", nil)
		require.NoError(t, err)
		assert.Equal(t, "{{ early 2 }}", out)
	})
}

func TestEngine_WithLaterPassFuncs_KeepsOtherActionsAsText(t *testing.T) {
	funcs := map[string]any{
		"late": func(args ...any) string { return "ok" },
		"obj":  func() map[string]string { return map[string]string{"Name": "n"} },
	}
	// emit returns a first-pass template that outputs text verbatim on the first pass.
	emit := func(text string) []byte {
		escaped := strings.ReplaceAll(text, "{{", "\x00")
		escaped = strings.ReplaceAll(escaped, "}}", `{{"}}"}}`)
		escaped = strings.ReplaceAll(escaped, "\x00", `{{"{{"}}`)

		return []byte("{{- recurse 1 -}}\n" + escaped)
	}

	tests := []struct {
		name string
		text string
		want string
	}{
		{name: "plain text", text: "hello", want: "hello"},
		{name: "allowed call with field and literal args", text: `{{ late .Local "a" 1 true }}`, want: "ok"},
		{name: "allowed call with trim markers", text: "a {{- late -}} b", want: "aokb"},
		{name: "field chain on allowed call", text: "{{obj.Name}}", want: "n"},
		{name: "escaped delimiters", text: `{{"{{"}} x {{"}}"}}`, want: "{{ x }}"},
		{name: "other string literal", text: "{{`x`}}", want: "{{`x`}}"},
		{name: "field chain on builtin", text: "{{(print 1).Name}}", want: "{{(print 1).Name}}"},
		{name: "range", text: "{{range 3}}x{{end}}", want: "{{range 3}}x{{end}}"},
		{name: "if", text: "{{if true}}x{{end}}", want: "{{if true}}x{{end}}"},
		{name: "with", text: "{{with 1}}x{{end}}", want: "{{with 1}}x{{end}}"},
		{name: "builtin function", text: "{{len `abcd`}}", want: "{{len `abcd`}}"},
		{name: "unknown function", text: "{{ nope 1 }}", want: "{{ nope 1 }}"},
		{name: "builtin as argument", text: "{{late (print 1)}}", want: "{{late (print 1)}}"},
		{name: "pipeline", text: "{{`a` | late}}", want: "{{`a` | late}}"},
		{name: "variable declaration", text: "{{$x := 1}}", want: "{{$x := 1}}"},
		{name: "bare field", text: "{{.Local}}", want: "{{.Local}}"},
		{name: "define", text: "{{define `t`}}x{{end}}", want: "{{define `t`}}x{{end}}"},
		{name: "template call", text: "{{template `t`}}", want: "{{template `t`}}"},
		{name: "comment", text: "a{{/* c */}}b", want: "a{{/* c */}}b"},
		{name: "unclosed action", text: "a {{ late", want: "a {{ late"},
		{name: "unclosed string", text: `{{ late "a }}`, want: `{{ late "a }}`},
		{name: "nested open", text: "{{ {{late}} }}", want: "{{ ok }}"},
		{name: "closing delimiter inside string", text: `{{ late "}}" }}`, want: "ok"},
		{name: "lone closing delimiter", text: "a }} b", want: "a }} b"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := fstest.MapFS{"t.stmpl": {Data: emit(tt.text)}}
			e := easytemplate.New(
				easytemplate.WithReadFileSystem(files),
				easytemplate.WithTemplateFuncs(funcs),
				easytemplate.WithLaterPassFuncs("late", "obj"),
			)
			require.NoError(t, e.Init(context.Background(), nil))

			out, err := e.TemplateString(context.Background(), "t.stmpl", nil)
			require.NoError(t, err)
			assert.Equal(t, tt.want, out)
		})
	}

	t.Run("default leaves later passes unrestricted", func(t *testing.T) {
		files := fstest.MapFS{"t.stmpl": {Data: emit("{{len `abcd`}}")}}
		e := easytemplate.New(easytemplate.WithReadFileSystem(files))
		require.NoError(t, e.Init(context.Background(), nil))

		out, err := e.TemplateString(context.Background(), "t.stmpl", nil)
		require.NoError(t, err)
		assert.Equal(t, "4", out)
	})
}
