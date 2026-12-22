package main

import (
	"bufio"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"runtime/debug"
	"strings"
	"time"

	"github.com/dop251/goja"
	"github.com/dop251/goja/ast"
	"github.com/dop251/goja/parser"
)

//go:embed cord.js
var cordAPI string

// Each cell has real async semantics. Preserve top-level bindings using
// accessors so closures keep observing assignments in subsequent cells.
func compileCell(code string) (*goja.Program, error) {
	tree, err := goja.Parse("cell.js", "(async function(){\n"+code+"\n})()", parser.WithDisableSourceMaps)
	if err != nil {
		return nil, err
	}
	if len(tree.Body) != 1 {
		return nil, errors.New("invalid cell")
	}
	expr, ok := tree.Body[0].(*ast.ExpressionStatement)
	if !ok {
		return nil, errors.New("invalid cell")
	}
	call, ok := expr.Expression.(*ast.CallExpression)
	if !ok {
		return nil, errors.New("invalid cell")
	}
	fn, ok := call.Callee.(*ast.FunctionLiteral)
	if !ok || !fn.Async {
		return nil, errors.New("invalid cell")
	}
	body := fn.Body.List
	var exports strings.Builder
	names := map[string]bool{}
	add := func(id *ast.Identifier) {
		if id == nil {
			return
		}
		name := id.Name.String()
		if names[name] {
			return
		}
		names[name] = true
		arg := "__v"
		if name == arg {
			arg = "__value"
		}
		fmt.Fprintf(&exports, "Object.defineProperty(globalThis,%q,{configurable:true,get:()=>%s,set:%s=>{%s=%s}});\n", name, name, arg, name, arg)
	}
	for _, stmt := range body {
		var list []*ast.Binding
		switch decl := stmt.(type) {
		case *ast.LexicalDeclaration:
			list = decl.List
		case *ast.VariableStatement:
			list = decl.List
		case *ast.FunctionDeclaration:
			add(decl.Function.Name)
		case *ast.ClassDeclaration:
			add(decl.Class.Name)
		}
		for _, binding := range list {
			if id, ok := binding.Target.(*ast.Identifier); ok {
				add(id)
			}
		}
	}
	if len(body) > 0 {
		if last, ok := body[len(body)-1].(*ast.ExpressionStatement); ok {
			body[len(body)-1] = &ast.ReturnStatement{Return: last.Idx0(), Argument: last.Expression}
		}
	}
	if exports.Len() != 0 {
		bind, err := goja.Parse("bindings.js", exports.String(), parser.WithDisableSourceMaps)
		if err != nil {
			return nil, err
		}
		n := len(body)
		if _, ok := body[n-1].(*ast.ReturnStatement); ok {
			n--
		}
		fn.Body.List = append(append(body[:n:n], bind.Body...), body[n:]...)
	}
	return goja.CompileAST(tree, true)
}

// Keep the interpreter in a separate child. It gets no filesystem, Node,
// network, environment or process APIs. Only JSON primitives cross the pipe.
func newVM(transport func(string) string) (*goja.Runtime, error) {
	vm := goja.New()
	vm.SetParserOptions(parser.WithDisableSourceMaps)
	vm.SetMaxCallStackSize(512)
	v, err := vm.RunString(cordAPI)
	if err != nil {
		return nil, err
	}
	f, ok := goja.AssertFunction(v)
	if !ok {
		return nil, errors.New("invalid Cord API")
	}
	_, err = f(goja.Undefined(), vm.ToValue(transport))
	return vm, err
}

func evalCell(vm *goja.Runtime, code string) (result string, err error) {
	program, err := compileCell(code)
	if err != nil {
		return "", err
	}
	value, err := vm.RunProgram(program)
	if err != nil {
		return "", err
	}
	promise, ok := value.Export().(*goja.Promise)
	if !ok {
		return "", errors.New("missing result promise")
	}
	switch promise.State() {
	case goja.PromiseStateRejected:
		return "", fmt.Errorf("JavaScript exception: %s", promise.Result().String())
	case goja.PromiseStatePending:
		return "", errors.New("cell returned an unresolved promise")
	}
	value = promise.Result()
	if goja.IsUndefined(value) {
		return "undefined", nil
	}
	if _, ok := value.(goja.String); ok {
		return value.String(), nil
	}
	returnJSON, ok := goja.AssertFunction(vm.Get("JSON").ToObject(vm).Get("stringify"))
	if !ok {
		return "", errors.New("JSON.stringify unavailable")
	}
	out, err := returnJSON(goja.Undefined(), value)
	if err != nil {
		return "", err
	}
	return out.String(), nil
}

type jsFrame struct {
	Call   json.RawMessage `json:"call,omitempty"`
	Result string          `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

func runJSWorker(input io.Reader, output io.Writer) error {
	debug.SetMemoryLimit(96 << 20)
	debug.SetMaxStack(8 << 20)
	go func() {
		for range time.Tick(250 * time.Millisecond) {
			var stats runtime.MemStats
			runtime.ReadMemStats(&stats)
			if stats.HeapAlloc > 160<<20 {
				panic("JS memory limit")
			}
		}
	}()
	in := bufio.NewScanner(input)
	in.Buffer(make([]byte, 65536), 8<<20)
	out := json.NewEncoder(output)
	vm, err := newVM(func(s string) string {
		if len(s) > 512<<10 {
			return `{"error":"request too large"}`
		}
		if out.Encode(jsFrame{Call: json.RawMessage(s)}) != nil || !in.Scan() {
			panic("lost host")
		}
		return in.Text()
	})
	if err != nil {
		return err
	}
	for in.Scan() {
		var code string
		if err := json.Unmarshal(in.Bytes(), &code); err != nil {
			return err
		}
		value, err := evalCell(vm, code)
		frame := jsFrame{Result: value}
		if err != nil {
			frame.Error = err.Error()
		}
		if len(frame.Result)+len(frame.Error) > 512<<10 {
			frame = jsFrame{Error: "output too large, return fewer rows"}
		}
		if err := out.Encode(frame); err != nil {
			return err
		}
	}
	return in.Err()
}
