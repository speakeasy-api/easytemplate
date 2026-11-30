// Package template contains methods that will template go text/templates files that may contain sjs snippets.
package template

//go:generate mockgen -destination=./mocks/template_mock.go -package mocks github.com/speakeasy-api/easytemplate/internal/template VM

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"text/template"
	"text/template/parse"

	"github.com/dop251/goja"
	"github.com/speakeasy-api/easytemplate/internal/utils"
	"github.com/speakeasy-api/easytemplate/internal/vm"
)

type (
	// WriteFunc represents a function that writes a file.
	WriteFunc func(string, []byte) error
	// ReadFunc represents a function that reads a file.
	ReadFunc func(string) ([]byte, error)
)

var sjsRegex = regexp.MustCompile("(?ms)(```sjs\\s*\\n*(.*?)sjs```)")

// Context is the context that is passed templates or js.
type Context struct {
	Global            any
	Local             any
	GlobalComputed    goja.Value
	LocalComputed     goja.Value
	RecursiveComputed goja.Value
	OutFile           string
}

type tmplContext struct {
	Global            any
	Local             any
	GlobalComputed    any
	LocalComputed     any
	RecursiveComputed any
	OutFile           string
}

// VM represents a virtual machine that can be used to run js.
type VM interface {
	Get(name string) goja.Value
	Set(name string, value any) error
	Run(ctx context.Context, name string, src string, opts ...vm.Option) (goja.Value, error)
	ToObject(val goja.Value) *goja.Object
}

// Templator extends the go text/template package to allow for sjs snippets.
type Templator struct {
	WriteFunc WriteFunc
	ReadFunc  ReadFunc
	TmplFuncs map[string]any
	Debug     bool
	// FileScriptsOnly restricts inline script evaluation to the first pass of
	// templates read through ReadFunc.
	FileScriptsOnly bool
	// LaterPassFuncs, when non-nil, is the complete set of template functions
	// available on recursive passes after the first. On those passes an action
	// must be a string literal or a plain call to one of these functions.
	LaterPassFuncs []string
	contextData    any
	globalComputed goja.Value
	baseTemplate   *template.Template
	laterTemplate  *template.Template
	laterFuncs     map[string]any
	outFile        string
}

// RebuildBaseTemplate creates a new base template from the current TmplFuncs.
// Child templates created via baseTemplate.New(name) share the function maps
// by pointer, avoiding per-template reflect.ValueOf and map copying overhead.
func (t *Templator) RebuildBaseTemplate() {
	t.baseTemplate = template.New("__base__").Funcs(t.TmplFuncs)

	t.laterTemplate = nil
	t.laterFuncs = nil
	if t.LaterPassFuncs != nil {
		laterFuncs := make(map[string]any, len(t.LaterPassFuncs))
		for _, name := range t.LaterPassFuncs {
			if fn, ok := t.TmplFuncs[name]; ok {
				laterFuncs[name] = fn
			}
		}
		t.laterFuncs = laterFuncs
		t.laterTemplate = template.New("__later__").Funcs(laterFuncs)
	}
}

// SetContextData allows the setting of global context for templating.
func (t *Templator) SetContextData(contextData any, globalComputed goja.Value) {
	t.contextData = contextData
	t.globalComputed = globalComputed
}

// TemplateFile will template a file and write the output to outFile.
func (t *Templator) TemplateFile(ctx context.Context, vm VM, templateFile, outFile string, inputData any) error {
	lastOutFile := t.outFile
	t.outFile = outFile
	defer func() { t.outFile = lastOutFile }()

	output, err := t.TemplateString(ctx, vm, templateFile, inputData)
	if err != nil {
		return err
	}

	if err := t.WriteFunc(outFile, []byte(output)); err != nil {
		return fmt.Errorf("failed to write file %s: %w", outFile, err)
	}

	return nil
}

type inlineScriptContext struct {
	renderedContent []string
}

func newInlineScriptContext() *inlineScriptContext {
	return &inlineScriptContext{
		renderedContent: []string{},
	}
}

func (c *inlineScriptContext) render(call goja.FunctionCall) goja.Value {
	c.renderedContent = append(c.renderedContent, call.Argument(0).String())

	return goja.Undefined()
}

// TemplateString will template the provided file and return the output as a string.
func (t *Templator) TemplateString(ctx context.Context, vm VM, templatePath string, inputData any) (out string, err error) {
	data, err := t.ReadFunc(templatePath)
	if err != nil {
		return "", fmt.Errorf("failed to read template file: %w", err)
	}

	return t.templateInput(ctx, vm, templatePath, string(data), inputData, true)
}

// TemplateStringInput will template the provided input string and return the output as a string.
func (t *Templator) TemplateStringInput(ctx context.Context, vm VM, name string, input string, inputData any) (out string, err error) {
	return t.templateInput(ctx, vm, name, input, inputData, false)
}

//nolint:funlen
func (t *Templator) templateInput(ctx context.Context, vm VM, name string, input string, inputData any, fromFile bool) (out string, err error) {
	defer func() {
		if e := recover(); e != nil {
			err = fmt.Errorf("failed to render template: %s", e)
		}
	}()

	localComputed, err := vm.Run(ctx, "localCreateComputedContextObject", `createComputedContextObject();`)
	if err != nil {
		return "", utils.HandleJSError("failed to create local computed context", err)
	}

	currentContext := vm.Get("context")
	defer func() {
		if resetErr := vm.Set("context", currentContext); resetErr != nil && err == nil {
			err = fmt.Errorf("failed to reset context: %w", resetErr)
		}
	}()

	currentRecursiveComputed := getRecursiveComputedContext(vm)
	localRecursiveComputed := currentRecursiveComputed

	numIterations := 1
	numRecursions, err := t.isRecursiveTemplate(input)
	if err != nil {
		return "", err
	}
	if numRecursions > 0 {
		numIterations = numRecursions + 1
		localRecursiveComputed, err = vm.Run(ctx, "recursiveCreateComputedContextObject", `createComputedContextObject();`)
		if err != nil {
			return "", utils.HandleJSError("failed to create recursive computed context", err)
		}
	}

	for i := 0; i < numIterations; i++ {
		context := &Context{
			Global:            t.contextData,
			GlobalComputed:    t.globalComputed,
			Local:             inputData,
			LocalComputed:     localComputed,
			RecursiveComputed: localRecursiveComputed,
			OutFile:           t.outFile,
		}

		if err := vm.Set("context", context); err != nil {
			return "", fmt.Errorf("failed to set context: %w", err)
		}

		evaluated, replacedLines, err := t.evaluatePassScripts(ctx, vm, name, input, fromFile, i)
		if err != nil {
			return "", err
		}

		// Get the computed context back as it might have been modified by the inline script
		localComputed = getLocalComputedContext(vm)

		tmplCtx := &tmplContext{
			Global:            context.Global,
			Local:             context.Local,
			GlobalComputed:    context.GlobalComputed.Export(),
			LocalComputed:     localComputed.Export(),
			RecursiveComputed: localRecursiveComputed.Export(),
			OutFile:           context.OutFile,
		}

		out, err = t.execTemplate(name, evaluated, tmplCtx, replacedLines, i > 0)
		if err != nil {
			return "", err
		}

		// Set the output as the input for the next iteration and update the computed context
		var cont bool
		input, cont, err = t.applyRecurseCanary(out)
		if err != nil {
			return "", err
		}
		// If the output is the same as the input, or no canary found, we don't need to continue
		if !cont || evaluated == out {
			break
		}
		localRecursiveComputed = getRecursiveComputedContext(vm)
	}

	return out, nil
}

// evaluatePassScripts evaluates inline scripts for a pass, unless
// FileScriptsOnly is set and this is not the first pass of a file template.
func (t *Templator) evaluatePassScripts(ctx context.Context, vm VM, name, input string, fromFile bool, pass int) (string, int, error) {
	if t.FileScriptsOnly && (!fromFile || pass > 0) {
		return input, 0, nil
	}

	return t.evaluateInlineScripts(ctx, vm, name, input)
}

func (t *Templator) evaluateInlineScripts(ctx context.Context, vm VM, templatePath, content string) (string, int, error) {
	replacedLines := 0

	evaluated, err := utils.ReplaceAllStringSubmatchFunc(sjsRegex, content, func(match []string) (string, error) {
		const expectedMatchLen = 3
		if len(match) != expectedMatchLen {
			return match[0], nil
		}

		output, err := t.execSJSBlock(ctx, vm, match[2], templatePath, findJSBlockLineNumber(content, match[2]))
		if err != nil {
			return "", err
		}

		replacedLines += strings.Count(match[1], "\n") - strings.Count(output, "\n")

		return output, nil
	})
	if err != nil {
		return "", 0, err
	}

	return evaluated, replacedLines, nil
}

func (t *Templator) execSJSBlock(ctx context.Context, v VM, js, templatePath string, jsBlockLineNumber int) (string, error) {
	currentRender := v.Get("render")

	c := newInlineScriptContext()
	if err := v.Set("render", c.render); err != nil {
		return "", fmt.Errorf("failed to set render function: %w", err)
	}

	if _, err := v.Run(ctx, templatePath, js, vm.WithStartingLineNumber(jsBlockLineNumber)); err != nil {
		return "", fmt.Errorf("failed to run inline script in %s:\n```sjs\n%ssjs```\n%w", templatePath, js, err)
	}

	if err := v.Set("render", currentRender); err != nil {
		return "", fmt.Errorf("failed to unset render function: %w", err)
	}

	return strings.Join(c.renderedContent, "\n"), nil
}

func getLocalComputedContext(vm VM) goja.Value {
	// Get the local context back as it might have been modified by the inline script
	contextVal := vm.Get("context")

	computedVal := vm.ToObject(contextVal).Get("LocalComputed")

	return computedVal
}

func getRecursiveComputedContext(vm VM) goja.Value {
	contextVal := vm.Get("context")
	if contextVal == goja.Undefined() {
		return goja.Undefined()
	}

	computedVal := vm.ToObject(contextVal).Get("RecursiveComputed")

	return computedVal
}

func (t *Templator) execTemplate(name string, tmplContent string, data any, replacedLines int, laterPass bool) (string, error) {
	if t.baseTemplate == nil {
		t.RebuildBaseTemplate()
	}

	var tmp *template.Template
	var err error
	if laterPass && t.laterTemplate != nil {
		tmp, err = t.parseLaterPass(name, tmplContent)
	} else {
		tmp, err = t.baseTemplate.New(name).Parse(tmplContent)
	}
	if err != nil {
		if t.Debug {
			//nolint:forbidigo
			fmt.Println(tmplContent)
		}
		return "", fmt.Errorf("failed to parse template: %w", err)
	}

	var buf bytes.Buffer

	if err := tmp.Execute(&buf, data); err != nil {
		err = adjustLineNumber(name, err, replacedLines)
		return "", fmt.Errorf("failed to execute template: %w", err)
	}

	return buf.String(), nil
}

// parseLaterPass parses the content of a recursive pass and rejects anything
// other than text, string literals and plain calls to LaterPassFuncs.
func (t *Templator) parseLaterPass(name, tmplContent string) (*template.Template, error) {
	trees, err := parse.Parse(name, tmplContent, "", "", t.laterFuncs)
	if err != nil {
		return nil, err
	}

	tree := trees[name]
	if tree == nil || len(trees) != 1 {
		return nil, fmt.Errorf("template: %s: template definitions are not permitted on a recursive pass", name)
	}

	if tree.Root != nil {
		for _, node := range tree.Root.Nodes {
			if err := t.checkLaterPassNode(name, node); err != nil {
				return nil, err
			}
		}
	}

	return t.laterTemplate.New(name).AddParseTree(name, tree)
}

func (t *Templator) checkLaterPassNode(name string, node parse.Node) error {
	notPermitted := fmt.Errorf("template: %s: %s is not permitted on a recursive pass: %.80q", name, describeNode(node), node.String())

	switch n := node.(type) {
	case *parse.TextNode, *parse.CommentNode:
		return nil
	case *parse.ActionNode:
		if n.Pipe == nil || len(n.Pipe.Decl) != 0 || len(n.Pipe.Cmds) != 1 {
			return notPermitted
		}

		args := n.Pipe.Cmds[0].Args
		if len(args) == 1 {
			if _, ok := args[0].(*parse.StringNode); ok {
				return nil
			}
		}

		// A field chain on an allowed niladic call, e.g. {{ late.Field }}.
		callee := args[0]
		if chain, ok := callee.(*parse.ChainNode); ok && len(args) == 1 {
			callee = chain.Node
		}

		ident, ok := callee.(*parse.IdentifierNode)
		if !ok {
			return notPermitted
		}
		if _, ok := t.laterFuncs[ident.Ident]; !ok {
			return notPermitted
		}

		for _, arg := range args[1:] {
			if !isPlainArg(arg) {
				return notPermitted
			}
		}

		return nil
	default:
		return notPermitted
	}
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

func describeNode(node parse.Node) string {
	switch node.(type) {
	case *parse.ActionNode:
		return "this action"
	case *parse.RangeNode:
		return "range"
	case *parse.IfNode:
		return "if"
	case *parse.WithNode:
		return "with"
	case *parse.TemplateNode:
		return "template"
	default:
		return "this construct"
	}
}

// Recurse will let the engine know how many times the template should execute.
func (t *Templator) Recurse(_ VM, numTimes int) (out string, err error) {
	if numTimes < 1 {
		return "", fmt.Errorf("recurse(%d) invalid: must recurse at least once", numTimes)
	}

	return fmt.Sprintf(canaryPlaceholder, strconv.Itoa(numTimes-1)), nil
}

var (
	canaryPlaceholder = "~-~SPEAKEASY_RECURSE_CANARY_%s~-~"
	canaryRegex       = regexp.MustCompile(fmt.Sprintf(canaryPlaceholder, `(\d+)`))
	recurseRegex      = regexp.MustCompile(`^{{-* *recurse (\d+) *-*}}$`)
)

func (t *Templator) isRecursiveTemplate(input string) (int, error) {
	lines := strings.Split(strings.ReplaceAll(input, "\r\n", "\n"), "\n")

	matches := recurseRegex.FindAllStringSubmatch(lines[0], -1)
	if len(matches) != 1 {
		return -1, nil
	}

	num, err := strconv.Atoi(matches[0][1])
	if err != nil {
		return 0, err
	}

	return num, nil
}

func (t *Templator) getCanaryNum(input string) (int, error) {
	matches := canaryRegex.FindAllStringSubmatch(input, -1)
	if len(matches) == 0 {
		return -1, nil
	}

	if len(matches) > 1 {
		return 0, fmt.Errorf("recurse canary found more than once in template. recurse should only be declared once per template")
	}

	num, err := strconv.Atoi(matches[0][1])
	if err != nil {
		return 0, err
	}

	return num, nil
}

func (t *Templator) applyRecurseCanary(input string) (string, bool, error) {
	num, err := t.getCanaryNum(input)
	if err != nil {
		return "", false, err
	}

	if num == -1 {
		return input, false, nil
	}

	replacementString := ""

	if num > 0 {
		replacementString = fmt.Sprintf(canaryPlaceholder, strconv.Itoa(num-1))
	}

	return strings.Replace(input, fmt.Sprintf(canaryPlaceholder, strconv.Itoa(num)), replacementString, 1), true, nil
}

func adjustLineNumber(name string, err error, replacedLines int) error {
	lineNumRegex, rErr := regexp.Compile(fmt.Sprintf(`template: %s:(\d+)`, regexp.QuoteMeta(name)))
	if rErr == nil {
		errMsg, rErr := utils.ReplaceAllStringSubmatchFunc(lineNumRegex, err.Error(), func(matches []string) (string, error) {
			if len(matches) != 2 { //nolint:mnd
				return matches[0], nil
			}

			currentLineNumber, err := strconv.Atoi(matches[1])
			if err != nil {
				return matches[0], nil //nolint:nilerr
			}

			return strings.Replace(matches[0], matches[1], strconv.Itoa(currentLineNumber+replacedLines), 1), nil
		})
		if rErr == nil {
			err = errors.New(errMsg)
		}
	}

	return err
}

func findJSBlockLineNumber(content string, block string) int {
	const replacement = "~-~BLOCK_REPLACEMENT~-~"

	content = strings.Replace(content, block, replacement, 1)

	lines := strings.Split(content, "\n")

	for i, line := range lines {
		if strings.Contains(line, replacement) {
			return i + 1
		}
	}

	return 0
}
