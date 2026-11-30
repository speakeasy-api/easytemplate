package easytemplate_test

import (
	"context"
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

		_, err = e.TemplateString(context.Background(), "other.stmpl", nil)
		require.ErrorContains(t, err, "not defined")
	})
}

func TestEngine_WithLaterPassFuncs_RestrictsActions(t *testing.T) {
	funcs := map[string]any{
		"late": func(args ...any) string { return "ok" },
		"obj":  func() map[string]string { return map[string]string{"Name": "n"} },
	}
	later := func(body string) []byte {
		return []byte("{{- recurse 1 -}}\n" + body)
	}
	open, closing := `{{"{{"}}`, `{{"}}"}}`

	tests := []struct {
		name    string
		body    string
		want    string
		wantErr bool
	}{
		{name: "plain text", body: "hello", want: "hello"},
		{name: "allowed call with field and literal args", body: open + ` late .Local "a" 1 true ` + closing, want: "ok"},
		{name: "string literal", body: open + "`x`" + closing, want: "x"},
		{name: "field chain on allowed call", body: open + "obj.Name" + closing, want: "n"},
		{name: "field chain on builtin", body: open + "(print 1).Name" + closing, wantErr: true},
		{name: "range", body: open + "range 3" + closing + "x" + open + "end" + closing, wantErr: true},
		{name: "if", body: open + "if true" + closing + "x" + open + "end" + closing, wantErr: true},
		{name: "with", body: open + "with 1" + closing + "x" + open + "end" + closing, wantErr: true},
		{name: "builtin function", body: open + "len `abcd`" + closing, wantErr: true},
		{name: "builtin as argument", body: open + "late (print 1)" + closing, wantErr: true},
		{name: "pipeline", body: open + "`a` | late" + closing, wantErr: true},
		{name: "variable declaration", body: open + "$x := 1" + closing, wantErr: true},
		{name: "bare field", body: open + ".Local" + closing, wantErr: true},
		{name: "define", body: open + "define `t`" + closing + "x" + open + "end" + closing, wantErr: true},
		{name: "template call", body: open + "template `t`" + closing, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := fstest.MapFS{"t.stmpl": {Data: later(tt.body)}}
			e := easytemplate.New(
				easytemplate.WithReadFileSystem(files),
				easytemplate.WithTemplateFuncs(funcs),
				easytemplate.WithLaterPassFuncs("late", "obj"),
			)
			require.NoError(t, e.Init(context.Background(), nil))

			out, err := e.TemplateString(context.Background(), "t.stmpl", nil)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, out)
		})
	}

	t.Run("default leaves later passes unrestricted", func(t *testing.T) {
		files := fstest.MapFS{"t.stmpl": {Data: later(open + "len `abcd`" + closing)}}
		e := easytemplate.New(easytemplate.WithReadFileSystem(files))
		require.NoError(t, e.Init(context.Background(), nil))

		out, err := e.TemplateString(context.Background(), "t.stmpl", nil)
		require.NoError(t, err)
		assert.Equal(t, "4", out)
	})
}
