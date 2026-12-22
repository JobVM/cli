// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package events_test

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/jobend"
)

// The log sink to BigQuery (Terraform events_bigquery) makes one table for
// all events. The first line with a field gives the column its type. A
// later line with another type of that field does not get in the table:
// BigQuery refuses the full row, with no message for the user. Thus a
// field of Details has one type in all events
// (TestDetailFieldHasOneType).

// dynamicKeys are the writes with a key that is not a constant: the text
// of the assignment and the keys that it can write.
var dynamicKeys = map[string][]string{
	// The states of the actions/cache wrappers (jobend.Guest.CacheWrappers).
	"ev.Details[k] = v": {"tar_wrapper", "zstdmt_wrapper", "unzstd_wrapper"},
	// jobend.Profile.CutKeys.
	"ev.Details[k] = true": cutKeys(),
	// jobend.Health.Flat.
	"ue.Details[k] = v": jobend.HealthKeys,
	// versionMeta of internal/server.
	"d[field] = textcut.Bytes(v, maxRefLen)": {"agent_version", "runner_version", "image", "image_name"},
	// bootFailure of internal/server.
	`ev.Details[k + "_error"] = sig.ReasonCode`: {"loader_error", "refusal_error"},
	`ev.Details[k + "_reason"] = sig.Reason`:    {"loader_reason", "refusal_reason"},
	`ev.Details[k + "_signal"] = sig.Via`:       {"loader_signal", "refusal_signal"},
}

// fixedMaps are the maps of Details whose keys are not in the source at the
// write. Each key of a map is a column in the table of the BigQuery sink,
// and a table has at most 10,000 columns. So a key must never come from a
// job, a workflow file or a repository: write a list of objects with the
// field "name" in place of such a map. The text tells the list of the keys.
var fixedMaps = map[string]string{
	"counts":            "jobend.SecurityKinds",
	"phases_ms":         "the phases of jobend.Points.Timeline",
	"steps_ms":          "the constant names of launcher.Steps.Mark",
	"wait_ms_by_reason": "the causes of holdwait.go",
	"kinds":             "the Kind constants of internal/runpaths",
	// The operator can add a name with controller_extra_env. A job cannot.
	"old_values": "the names of the JOBVM_* settings of the controller",
	"new_values": "the names of the JOBVM_* settings of the controller",
	"values":     "the names of the JOBVM_* settings of the controller",

	// The maps in the objects of rawObjects. TestRawObjectsHaveFixedKeys
	// checks that the parser drops each other key.
	"health.job.psi":            "jobend.PSIKeys",
	"health.job.stall_ms":       "jobend.PSIKeys",
	"health.steps.psi":          "jobend.PSIKeys",
	"health.steps.stall_ms":     "jobend.PSIKeys",
	"health.groups.psi":         "none: the parser drops the map",
	"health.groups.stall_ms":    "none: the parser drops the map",
	"profile.cpu.langs":         "profileLangs",
	"profile.cpu.waits":         "profileWaits",
	"profile.offcpu.langs":      "profileLangs",
	"profile.offcpu.waits":      "profileWaits",
	"profile.steps.waits":       "profileWaits",
	"profile.steps.cg.stall_ms": "cgStallKeys",
	"profile.cg.usage.stall_ms": "cgStallKeys",
	"profile.tls.alpn":          "tlsALPN",
	"profile.inv.sizes":         "jobend.InvSizes",
	"profile.files_cut":         "jobend.FileCutNames",
}

// rawObjects are the fields with a json.RawMessage, with a value of the
// Go type that makes the JSON.
var rawObjects = map[string]any{
	"events":         []jobend.SecurityEvent{},
	"health":         jobend.Health{},
	"profile":        jobend.Profile{},
	"step_name_list": []jobend.StepName{},
}

func cutKeys() []string {
	var out []string
	for _, k := range jobend.FileCutNames {
		out = append(out, k+"_cut")
	}
	return out
}

// typeUse is one write of a Details field.
type typeUse struct{ kind, pos string }

// mark says that a variable or the result of a function is a Details map
// (prefix "") or the object of a field in it (prefix "carbon.").
type mark struct {
	o      types.Object
	prefix string
}

// detailScan finds the writes of Event.Details in the source of the
// module. It follows a map through variables, parameters, results, the
// functions of the package maps and a copy in a loop. It also follows a
// list of pairs (kv ...any), and a map in a field of another struct.
type detailScan struct {
	fset  *token.FileSet
	info  *types.Info
	files []*ast.File

	field types.Object // Event.Details
	marks map[mark]bool
	grew  bool

	uses map[string]map[typeUse]bool // "key" or "key.sub"
	lost map[string]bool             // the writes that the scan cannot read
	dyn  map[string]bool             // the used keys of dynamicKeys
	recs map[string]bool             // the used names of fixedMaps and rawObjects
}

// eventsPkg is the package of Event.
const eventsPkg = "github.com/jobvm/cli/internal/events"

type importFunc func(string) (*types.Package, error)

func (f importFunc) Import(p string) (*types.Package, error) { return f(p) }

// scanModule type-checks each package below dir and runs the scan. The
// packages of other modules come from the export data of the build cache.
func scanModule(t *testing.T, dir string) *detailScan {
	t.Helper()
	cmd := exec.Command("go", "list", "-export", "-deps", "-json=ImportPath,Export,GoFiles,Dir,Module,ImportMap", "./...")
	cmd.Dir = dir
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	s := &detailScan{fset: token.NewFileSet(), marks: map[mark]bool{}, uses: map[string]map[typeUse]bool{}, lost: map[string]bool{}, dyn: map[string]bool{}, recs: map[string]bool{},
		info: &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}}}
	export, src := map[string]string{}, map[string]*types.Package{}
	gc := importer.ForCompiler(s.fset, "gc", func(path string) (io.ReadCloser, error) {
		if export[path] == "" {
			return nil, errors.New("no export data of " + path)
		}
		return os.Open(export[path])
	})
	dec := json.NewDecoder(strings.NewReader(string(out)))
	for {
		var p struct { // -deps: a package comes after the packages that it imports
			ImportPath, Export, Dir string
			GoFiles                 []string
			ImportMap               map[string]string
			Module                  *struct{ Main bool }
		}
		if err := dec.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if p.Module == nil || !p.Module.Main {
			export[p.ImportPath] = p.Export
			continue
		}
		var files []*ast.File
		for _, f := range p.GoFiles {
			af, err := parser.ParseFile(s.fset, filepath.Join(p.Dir, f), nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, af)
		}
		conf := types.Config{Importer: importFunc(func(path string) (*types.Package, error) {
			if m := p.ImportMap[path]; m != "" {
				path = m
			}
			if path == "unsafe" {
				return types.Unsafe, nil
			}
			if tp := src[path]; tp != nil {
				return tp, nil
			}
			return gc.Import(path)
		})}
		if src[p.ImportPath], err = conf.Check(p.ImportPath, s.fset, files, s.info); err != nil {
			t.Fatalf("%s: %v", p.ImportPath, err)
		}
		s.files = append(s.files, files...)
	}
	ev := src[eventsPkg].Scope().Lookup("Event").Type().Underlying().(*types.Struct)
	for i := range ev.NumFields() {
		if f := ev.Field(i); f.Name() == "Details" {
			s.field = f
		}
	}
	if s.field == nil {
		t.Fatal("no field Event.Details")
	}
	for s.grew = true; s.grew; { // until no round adds a mark
		s.grew = false
		for _, f := range s.files {
			ast.PreorderStack(f, nil, func(n ast.Node, stack []ast.Node) bool { s.node(n, stack); return true })
		}
	}
	return s
}

func (s *detailScan) at(n ast.Node) string {
	p := s.fset.Position(n.Pos())
	_, name, _ := strings.Cut(p.Filename, "/controller/")
	return fmt.Sprintf("%s:%d", name, p.Line)
}

func (s *detailScan) mark(o types.Object, prefix string) {
	if m := (mark{o, prefix}); o != nil && !s.marks[m] {
		s.marks[m], s.grew = true, true
	}
}

// prefixes returns the marks of an object.
func (s *detailScan) prefixes(o types.Object) []string {
	var out []string
	if o != nil {
		for m := range s.marks {
			if m.o == o {
				out = append(out, m.prefix)
			}
		}
	}
	return out
}

func (s *detailScan) object(e ast.Expr) types.Object {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		if o := s.info.Uses[x]; o != nil {
			return o
		}
		return s.info.Defs[x]
	case *ast.SelectorExpr:
		return s.info.Uses[x.Sel]
	}
	return nil
}

// maps returns the marks of an expression: the field Details or a marked
// variable.
func (s *detailScan) maps(e ast.Expr) []string {
	o := s.object(e)
	if o != nil && o == s.field {
		return []string{""}
	}
	return s.prefixes(o)
}

func isAnyMap(t types.Type) bool {
	m, ok := t.Underlying().(*types.Map)
	return ok && types.IsInterface(m.Elem())
}

func isAnySlice(t types.Type) bool {
	m, ok := t.Underlying().(*types.Slice)
	return ok && types.IsInterface(m.Elem())
}

// isMapSlice tells if t is a list of map[string]any.
func isMapSlice(t types.Type) bool {
	if t == nil {
		return false
	}
	m, ok := t.Underlying().(*types.Slice)
	return ok && isAnyMap(m.Elem())
}

// isRaw tells if t is json.RawMessage. It is an alias of a type of another
// package below encoding/json, so the name of the type is not a test.
func isRaw(t types.Type) bool {
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Pkg() != nil && strings.HasPrefix(n.Obj().Pkg().Path(), "encoding/json")
}

// flow reads the source e of a map (or of a list of pairs or maps).
func (s *detailScan) flow(e ast.Expr, prefix string) {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident, *ast.SelectorExpr:
		switch o := s.object(x).(type) {
		case *types.Var:
			if o != s.field {
				s.mark(o, prefix)
			}
		}
	case *ast.CallExpr:
		o := s.object(x.Fun)
		if _, ok := o.(*types.Builtin); ok && o.Name() == "append" {
			s.flow(x.Args[0], prefix)
			if isMapSlice(s.info.Types[x].Type) {
				for _, a := range x.Args[1:] {
					s.flow(a, prefix)
				}
				return
			}
			s.pairs(x.Args[1:], x.Ellipsis.IsValid(), prefix)
			return
		}
		if o != nil && o.Pkg() != nil && o.Pkg().Path() == "maps" {
			for _, a := range x.Args {
				s.flow(a, prefix)
			}
			return
		}
		s.mark(o, prefix)
	case *ast.CompositeLit:
		if t := s.info.Types[x].Type; isAnySlice(t) {
			s.pairs(x.Elts, false, prefix)
			return
		} else if isMapSlice(t) {
			for _, el := range x.Elts {
				s.flow(el, prefix)
			}
			return
		}
		for _, el := range x.Elts {
			if kv, ok := el.(*ast.KeyValueExpr); ok {
				s.write(kv.Key, kv.Value, prefix, "")
			}
		}
	}
}

// pairs reads a list of keys and values. spread: the last one is "kv...".
func (s *detailScan) pairs(l []ast.Expr, spread bool, prefix string) {
	if spread {
		s.flow(l[len(l)-1], prefix)
		return
	}
	for i := 0; i+1 < len(l); i += 2 {
		s.write(l[i], l[i+1], prefix, "")
	}
}

// kindOf gives the BigQuery type of the JSON value of a Go type.
func kindOf(t types.Type) string {
	if isRaw(t) {
		return "record"
	}
	switch u := t.Underlying().(type) {
	case *types.Basic:
		switch {
		case u.Info()&types.IsString != 0:
			return "string"
		case u.Info()&types.IsBoolean != 0:
			return "bool"
		case u.Info()&types.IsNumeric != 0:
			return "number"
		}
	case *types.Slice:
		if k := kindOf(u.Elem()); k != "" {
			return "list of " + k
		}
	case *types.Map:
		return "record"
	}
	return ""
}

// write reads one field. text is the assignment, for dynamicKeys.
func (s *detailScan) write(k, v ast.Expr, prefix, text string) {
	var keys []string
	if tv := s.info.Types[k]; tv.Value != nil && tv.Value.Kind() == constant.String {
		keys = []string{constant.StringVal(tv.Value)}
	} else if keys = dynamicKeys[text]; keys == nil {
		s.lost[s.at(k)+": a key that is not a constant: "+text] = true
		return
	} else {
		s.dyn[text] = true
	}
	t := s.info.Types[v].Type
	if t == nil {
		if o := s.object(v); o != nil {
			t = o.Type()
		}
	}
	if t == types.Typ[types.UntypedNil] {
		return // the writer drops it
	}
	kind := ""
	if t != nil {
		kind = kindOf(t)
	}
	if kind == "" {
		s.lost[fmt.Sprintf("%s: %s%s has the type %v", s.at(v), prefix, keys[0], t)] = true
		return
	}
	for _, key := range keys {
		// BigQuery column names have no letter case.
		name := strings.ToLower(prefix + key)
		if s.uses[name] == nil {
			s.uses[name] = map[typeUse]bool{}
		}
		s.uses[name][typeUse{kind, s.at(v)}] = true
		switch {
		case !strings.Contains(kind, "record"):
		case isAnyMap(t) || isMapSlice(t):
			s.flow(v, name+".")
		case isRaw(t):
			s.recs[name] = true
			if _, ok := rawObjects[name]; !ok {
				s.lost[s.at(v)+": details."+name+" is JSON of a type that rawObjects does not have"] = true
			}
		default:
			s.recs[name] = true
			if fixedMaps[name] == "" {
				s.lost[s.at(v)+": details."+name+" is a map that fixedMaps does not have; each key is a BigQuery column"] = true
			}
		}
	}
}

func (s *detailScan) text(l, r ast.Expr) string {
	return types.ExprString(l) + " = " + types.ExprString(r)
}

// node reads one node of the source. stack has the nodes around it.
func (s *detailScan) node(n ast.Node, stack []ast.Node) {
	switch x := n.(type) {
	case *ast.KeyValueExpr:
		if id, ok := x.Key.(*ast.Ident); ok {
			if f, ok := s.info.Uses[id].(*types.Var); ok && f.IsField() {
				for _, p := range s.maps(id) {
					s.flow(x.Value, p)
				}
			}
		}
	case *ast.CompositeLit: // T{a, b}: the fields have no names
		t := s.info.Types[x].Type
		if t == nil {
			return
		}
		if st, ok := t.Underlying().(*types.Struct); ok {
			for i, el := range x.Elts {
				if _, named := el.(*ast.KeyValueExpr); named {
					break
				}
				for _, p := range s.prefixes(st.Field(i)) {
					s.flow(el, p)
				}
			}
		}
	case *ast.AssignStmt:
		for i, l := range x.Lhs {
			ix, index := ast.Unparen(l).(*ast.IndexExpr)
			if !index {
				for _, p := range s.maps(l) {
					s.flow(x.Rhs[min(i, len(x.Rhs)-1)], p)
				}
				continue
			}
			for _, p := range s.maps(ix.X) {
				if len(x.Lhs) != len(x.Rhs) {
					s.lost[s.at(l)+": a value of a call with more results"] = true
				} else if !s.copied(ix, x.Rhs[i], stack, p) {
					s.write(ix.Index, x.Rhs[i], p, s.text(l, x.Rhs[i]))
				}
			}
		}
	case *ast.ValueSpec:
		for i, name := range x.Names {
			for _, p := range s.prefixes(s.info.Defs[name]) {
				if i < len(x.Values) {
					s.flow(x.Values[i], p)
				}
			}
		}
	case *ast.ReturnStmt:
		fn, res := s.around(stack)
		for _, p := range s.prefixes(fn) {
			for _, r := range x.Results {
				if t := s.info.Types[r].Type; t != nil && isAnyMap(t) {
					s.flow(r, p)
				}
			}
			for _, o := range res {
				s.mark(o, p)
			}
		}
	case *ast.CallExpr:
		s.call(x)
	}
}

// copied reads d[k] = v in "for k, v := range m" and d[k] = kv[i+1] of a
// list of pairs: the source is then m or kv.
func (s *detailScan) copied(ix *ast.IndexExpr, v ast.Expr, stack []ast.Node, prefix string) bool {
	if val, ok := ast.Unparen(v).(*ast.IndexExpr); ok {
		if o := s.object(val.X); o != nil && isAnySlice(o.Type()) {
			s.mark(o, prefix)
			return true
		}
	}
	for _, p := range stack {
		r, ok := p.(*ast.RangeStmt)
		if !ok || r.Key == nil || r.Value == nil || s.object(r.Key) != s.object(ix.Index) || s.object(r.Value) != s.object(v) || s.object(v) == nil {
			continue
		}
		if t := s.info.Types[r.X].Type; t != nil && isAnyMap(t) {
			s.flow(r.X, prefix)
			return true
		}
	}
	return false
}

// around returns the function around a node and its named map results. For
// "f := func() ..." it is the variable f.
func (s *detailScan) around(stack []ast.Node) (types.Object, []types.Object) {
	for i := len(stack) - 1; i >= 0; i-- {
		var o types.Object
		var ft *ast.FuncType
		switch f := stack[i].(type) {
		case *ast.FuncDecl:
			o, ft = s.info.Defs[f.Name], f.Type
		case *ast.FuncLit:
			o, ft = s.litName(f, stack[:i]), f.Type
		default:
			continue
		}
		var res []types.Object
		if ft.Results != nil {
			for _, fl := range ft.Results.List {
				for _, name := range fl.Names {
					if d := s.info.Defs[name]; d != nil && isAnyMap(d.Type()) {
						res = append(res, d)
					}
				}
			}
		}
		return o, res
	}
	return nil, nil
}

func (s *detailScan) litName(f *ast.FuncLit, stack []ast.Node) types.Object {
	if as, ok := stack[len(stack)-1].(*ast.AssignStmt); ok && len(as.Lhs) == len(as.Rhs) {
		if j := slices.Index(as.Rhs, ast.Expr(f)); j >= 0 {
			return s.object(as.Lhs[j])
		}
	}
	return nil
}

// call joins the arguments of a call with the parameters.
func (s *detailScan) call(x *ast.CallExpr) {
	o := s.object(x.Fun)
	if o == nil {
		return
	}
	if o.Pkg() != nil && o.Pkg().Path() == "maps" && o.Name() == "Copy" {
		for _, p := range s.maps(x.Args[0]) {
			s.flow(x.Args[1], p)
		}
		return
	}
	sig, ok := o.Type().Underlying().(*types.Signature)
	if !ok {
		return
	}
	for i := range sig.Params().Len() {
		par := sig.Params().At(i)
		if i >= len(x.Args) {
			return
		}
		switch {
		case isAnyMap(par.Type()):
			for _, p := range s.prefixes(par) {
				s.flow(x.Args[i], p)
			}
			for _, p := range s.maps(x.Args[i]) {
				s.mark(par, p)
			}
		case sig.Variadic() && i == sig.Params().Len()-1 && isAnySlice(par.Type()):
			for _, p := range s.prefixes(par) {
				s.pairs(x.Args[i:], x.Ellipsis.IsValid(), p)
			}
		}
	}
}

// conflicts returns one line for each field with two types.
func (s *detailScan) conflicts() []string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(s.uses)) {
		kinds := map[string][]string{}
		for u := range s.uses[k] {
			kinds[u.kind] = append(kinds[u.kind], u.pos)
		}
		if len(kinds) < 2 {
			continue
		}
		line := "details." + k + " has more than one type:"
		for _, kind := range slices.Sorted(maps.Keys(kinds)) {
			slices.Sort(kinds[kind])
			line += "\n  " + kind + " at " + strings.Join(kinds[kind], ", ")
		}
		out = append(out, line)
	}
	return out
}

// Each field of Details has one type in all events, also a field of an
// object in it. When this test fails, give one of the fields a new name.
// Do not change the type of the old name: the table of an install that
// runs already keeps the type of its column.
func TestDetailFieldHasOneType(t *testing.T) {
	events.NeedSourceRepo(t)
	s := scanModule(t, "../..")
	if len(s.uses) < 400 {
		t.Fatalf("the scan found %d fields only", len(s.uses))
	}
	for _, l := range s.conflicts() {
		t.Error(l)
	}
	for l := range s.lost {
		t.Errorf("the scan cannot read this write; make the key a constant or add it to dynamicKeys: %s", l)
	}
	for _, l := range slices.Concat(slices.Sorted(maps.Keys(rawObjects)), slices.Sorted(maps.Keys(fixedMaps))) {
		if !strings.Contains(l, ".") && !s.recs[l] {
			t.Errorf("fixedMaps or rawObjects has a field that is not in the code: %s", l)
		}
	}
	for text := range dynamicKeys {
		if !s.dyn[text] {
			t.Errorf("dynamicKeys has a write that is not in the code: %s", text)
		}
	}
}

// mapPaths returns the path of each map in the JSON of the type t.
func mapPaths(t reflect.Type, path string, seen []reflect.Type) []string {
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array:
		return mapPaths(t.Elem(), path, seen)
	case reflect.Map:
		return append(mapPaths(t.Elem(), path+".*", seen), path)
	case reflect.Interface:
		return []string{path + " (any)"}
	case reflect.Struct:
		if t == reflect.TypeFor[time.Time]() || slices.Contains(seen, t) {
			return nil
		}
		var out []string
		for i := range t.NumField() {
			f := t.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			switch {
			case name == "-" || !f.IsExported() && !f.Anonymous:
			case f.Anonymous && name == "":
				out = append(out, mapPaths(f.Type, path, append(seen, t))...)
			default:
				out = append(out, mapPaths(f.Type, path+"."+cmp.Or(name, f.Name), append(seen, t))...)
			}
		}
		return out
	}
	return nil
}

// freeKeys is a report of a VM with the key "evil" in each map. A job can
// write such a report, and an old image sends the old names.
var freeKeys = map[string]string{
	"health": `{"v":1,"job":{"n":1,"psi":{"cpu":[1,2],"evil":[1,2]},"stall_ms":{"cpu":1,"evil":1}},
 "steps":[{"step":"s","psi":{"cpu":[1,2],"evil":[1,2]},"stall_ms":{"cpu":1,"evil":1}}],
 "groups":[{"host":"github","psi":{"cpu":[1,2],"evil":[1,2]},"stall_ms":{"evil":1}}]}`,
	"profile": `{"v":1,"parts":["cpu","build"],
 "cpu":{"hz":99,"samples":1,"langs":{"go":1,"evil":1},"waits":{"io":1,"evil":1}},
 "offcpu":{"hz":99,"samples":1,"langs":{"go":1,"evil":1},"waits":{"io":1,"evil":1}},
 "steps":[{"step":"s","waits":{"io":1,"evil":1},"cg":{"stall_ms":{"cpu":1,"evil":1}}}],
 "tls":{"hellos":1,"alpn":{"h2":1,"evil":1}},"inv":{"sizes":{"work":1,"evil":1}},"files_cut":{"net":1,"evil":1},
 "cg":{"usage":{"stall_ms":{"cpu":1,"evil":1}}},
 "build":{"tools":[{"tool":"ccache","src":"stats","reasons":{"evil":1}}]}}`,
}

// The objects that a VM sends have no key of the VM in the log line: the
// table of the BigQuery sink gets a column for each key.
func TestRawObjectsHaveFixedKeys(t *testing.T) {
	var paths []string
	for name, v := range rawObjects {
		paths = append(paths, mapPaths(reflect.TypeOf(v), name, nil)...)
	}
	slices.Sort(paths)
	for _, p := range paths {
		if fixedMaps[p] == "" {
			t.Errorf("details.%s is a map that fixedMaps does not have: use a list of objects with a name", p)
		}
	}
	for p := range fixedMaps {
		if strings.Contains(p, ".") && !slices.Contains(paths, p) {
			t.Errorf("fixedMaps has a map that is not in the types: %s", p)
		}
	}
	for name, in := range freeKeys {
		var raw, out any
		if err := json.Unmarshal([]byte(in), &raw); err != nil {
			t.Fatal(name, err)
		}
		for _, p := range paths {
			if field, ok := strings.CutPrefix(p, name+"."); ok && !hasKey(raw, strings.Split(field, ".")) {
				t.Errorf("%s: the test report has no key evil in %s", name, field)
			}
		}
		var v any
		ok := false
		if name == "health" {
			v, ok = jobend.ParseHealth(in, func(string) bool { return true })
		} else {
			v, ok = jobend.ParseProfile(in)
		}
		b, err := json.Marshal(v)
		if !ok || err != nil || json.Unmarshal(b, &out) != nil {
			t.Fatalf("%s refused: %v", name, err)
		}
		if strings.Contains(string(b), `"evil":`) {
			t.Errorf("%s: a key of the VM is in the event: %s", name, b)
		}
	}
}

// hasKey tells if the object at path, through lists, has the key "evil".
func hasKey(v any, path []string) bool {
	switch x := v.(type) {
	case []any:
		return slices.ContainsFunc(x, func(e any) bool { return hasKey(e, path) })
	case map[string]any:
		if len(path) == 0 {
			return x["evil"] != nil
		}
		return hasKey(x[path[0]], path[1:])
	}
	return false
}
