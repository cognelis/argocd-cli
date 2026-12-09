// Package customize runs Argo CD resource health and action rules locally.
package customize

import (
	"bytes"
	"compress/gzip"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/yuin/gopher-lua"
	luajson "layeh.com/gopher-json"
)

//go:embed scripts.json.gz
var compressed []byte
var builtins = sync.OnceValues(func() (map[string]string, error) {
	r, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var scripts map[string]string
	err = json.NewDecoder(r).Decode(&scripts)
	return scripts, err
})

func Builtin(groupKind, filename string) (string, error) {
	scripts, err := builtins()
	if err != nil {
		return "", err
	}
	if script := scripts[groupKind+"/"+filename]; script != "" {
		return script, nil
	}
	if filename == "health.lua" {
		for _, p := range slices.Sorted(maps.Keys(scripts)) {
			if !strings.HasSuffix(p, "/health.lua") || !strings.Contains(p, "_") {
				continue
			}
			if ok, _ := path.Match(strings.ReplaceAll(path.Dir(p), "_", "*"), groupKind); ok {
				return scripts[p], nil
			}
		}
	}
	return "", nil
}

// Run exposes date and time to manifests, keeping process, filesystem and network access outside the Lua VM.
func Run(ctx context.Context, script string, obj any, params map[string]string, open bool) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	l := lua.NewState(lua.Options{SkipOpenLibs: true})
	defer l.Close()
	l.SetContext(ctx)
	type library struct {
		name string
		open lua.LGFunction
	}
	libraries := []library{{lua.BaseLibName, lua.OpenBase}, {lua.TabLibName, lua.OpenTable}, {lua.OsLibName, lua.OpenOs}}
	if open {
		libraries = append(libraries, library{lua.StringLibName, lua.OpenString}, library{lua.MathLibName, lua.OpenMath}, library{lua.CoroutineLibName, lua.OpenCoroutine})
	}
	for _, lib := range libraries {
		if err := l.CallByParam(lua.P{Fn: l.NewFunction(lib.open), Protect: true}, lua.LString(lib.name)); err != nil {
			return nil, err
		}
	}
	osTable := l.GetGlobal("os").(*lua.LTable)
	var remove []lua.LValue
	osTable.ForEach(func(k, v lua.LValue) {
		if s := k.String(); s != "date" && s != "time" {
			remove = append(remove, k)
		}
	})
	for _, k := range remove {
		osTable.RawSet(k, lua.LNil)
	}
	for _, key := range []string{"dofile", "loadfile", "module", "print"} {
		l.SetGlobal(key, lua.LNil)
	}
	l.SetGlobal("require", l.NewFunction(func(l *lua.LState) int {
		key := l.CheckString(1)
		if key != "os" && key != "table" && (!open || key != "string" && key != "math" && key != "coroutine") {
			l.RaiseError("module unavailable")
			return 0
		}
		l.Push(l.GetGlobal(key))
		return 1
	}))
	b, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}
	v, err := luajson.Decode(l, b)
	if err != nil {
		return nil, err
	}
	l.SetGlobal("obj", v)
	parameters := l.NewTable()
	for k, v := range params {
		parameters.RawSetString(k, lua.LString(v))
	}
	l.SetGlobal("actionParams", parameters)
	if err := l.DoString(script); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("resource Lua script failed")
	}
	value := l.Get(-1)
	if value.Type() == lua.LTNil {
		return json.RawMessage("null"), nil
	}
	if value.Type() != lua.LTTable {
		return nil, fmt.Errorf("resource Lua script returned %s, expected a table", value.Type())
	}
	data, err := luajson.Encode(value)
	if err != nil {
		return nil, errors.New("resource Lua script returned an invalid object")
	}
	return data, nil
}
