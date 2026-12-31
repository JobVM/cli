// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package compact keeps many values of one struct type in little memory.
//
// A job fact of the optimizer needs about 2,300 bytes as a Go struct with its
// maps and strings, and about 300 bytes in a List. A List has one encoded
// string for each value: only the fields that are not zero, numbers with as
// many bytes as they need, and a number in place of a text that repeats
// (Strings). A read decodes one value at a time.
//
// The encoding is only for the memory of one process. Do not store it.
package compact

import (
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"iter"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// List is a list of values. The zero value is an empty list. A copy of a List
// shares its values. More than one goroutine can read a List, also while no
// goroutine appends to a List with the same Strings.
type List[T any] struct {
	strs *Strings
	rows []string
}

// NewList starts a list. Lists with the same Strings keep a text one time.
func NewList[T any](s *Strings) List[T] { return List[T]{strs: s} }

// Of makes a list of values.
func Of[T any](vs ...T) List[T] {
	var l List[T]
	l.Append(vs...)
	return l
}

// Append adds values.
func (l *List[T]) Append(vs ...T) {
	if l.strs == nil {
		l.strs = &Strings{}
	}
	for i := range vs {
		l.rows = append(l.rows, l.strs.encode(planOf[T](), reflect.ValueOf(&vs[i]).Elem()))
	}
}

// Set replaces the value i. Do not use it on a list that has a copy.
func (l *List[T]) Set(i int, v T) {
	l.rows[i] = l.strs.encode(planOf[T](), reflect.ValueOf(&v).Elem())
}

// Len is the number of values.
func (l List[T]) Len() int { return len(l.rows) }

// Bytes is the memory of the values, without the common texts.
func (l List[T]) Bytes() int64 {
	n := int64(0)
	for _, r := range l.rows {
		n += int64(len(r)) + 16
	}
	return n
}

// At decodes the value i.
func (l List[T]) At(i int) T {
	var v T
	l.strs.decode(planOf[T](), l.rows[i], reflect.ValueOf(&v).Elem())
	return v
}

// All gives each value.
func (l List[T]) All() iter.Seq[T] {
	return func(yield func(T) bool) {
		for i := range l.rows {
			if !yield(l.At(i)) {
				return
			}
		}
	}
}

// Slice is the part from i to before j.
func (l List[T]) Slice(i, j int) List[T] {
	return List[T]{strs: l.strs, rows: l.rows[i:j:j]}
}

// Pick is the list of the values with these indexes.
func (l List[T]) Pick(idx []int32) List[T] {
	out := List[T]{strs: l.strs, rows: make([]string, len(idx))}
	for i, n := range idx {
		out.rows[i] = l.rows[n]
	}
	return out
}

// Filter is the list of the values that keep accepts.
func (l List[T]) Filter(keep func(T) bool) List[T] {
	var idx []int32
	for i := range l.rows {
		if keep(l.At(i)) {
			idx = append(idx, int32(i))
		}
	}
	if len(idx) == len(l.rows) {
		return l.Slice(0, len(l.rows))
	}
	return l.Pick(idx)
}

// Values decodes all values. Only a test or a small list needs it.
func (l List[T]) Values() []T {
	out := make([]T, 0, len(l.rows))
	return slices.AppendSeq(out, l.All())
}

// MarshalJSON gives the JSON list of the values.
func (l List[T]) MarshalJSON() ([]byte, error) { return json.Marshal(l.Values()) }

// Strings keeps the texts of one or more lists.
type Strings struct {
	ids  map[string]uint32
	strs []string
	seen map[*field]*seen
}

// seen counts the texts of one field.
type seen struct{ n, first int }

// uniqueAfter is the number of texts after which a field with a new text in
// more than half of its values is a field of IDs. Its texts are then in the
// value and not in Strings.
const uniqueAfter = 512

// Done ends the appends: it frees the memory that only they need.
func (s *Strings) Done() { s.ids, s.seen = nil, nil }

// The kinds of an encoded text: the low 2 bits of its first number.
const (
	textID  = iota // the index in Strings
	textNum        // a decimal number without leading zeros
	textRaw        // the length, and then the bytes
	textHex        // the number of bytes, and then the bytes of a hex text
)

func (s *Strings) text(b []byte, f *field, v string) []byte {
	if s.ids == nil {
		s.ids, s.seen = map[string]uint32{}, map[*field]*seen{}
		for i, x := range s.strs {
			s.ids[x] = uint32(i)
		}
	}
	id, ok := s.ids[v]
	c := s.seen[f]
	if c == nil {
		c = &seen{}
		s.seen[f] = c
	}
	c.n++
	if ok {
		return binary.AppendUvarint(b, uint64(id)<<2|textID)
	}
	c.first++
	if n, ok := number(v); ok {
		return binary.AppendUvarint(b, n<<2|textNum)
	}
	if c.n > uniqueAfter && 2*c.first > c.n || len(v) > 1000 {
		if len(v) >= 8 && len(v)%2 == 0 && isHex(v) {
			raw, _ := hex.DecodeString(v)
			return append(binary.AppendUvarint(b, uint64(len(raw))<<2|textHex), raw...)
		}
		return append(binary.AppendUvarint(b, uint64(len(v))<<2|textRaw), v...)
	}
	v = strings.Clone(v) // v can be a part of a large line
	id = uint32(len(s.strs))
	s.ids[v], s.strs = id, append(s.strs, v)
	return binary.AppendUvarint(b, uint64(id)<<2|textID)
}

// number is the value of a text that strconv.FormatUint gives back.
func number(v string) (uint64, bool) {
	if v == "" || len(v) > 18 || v[0] == '0' && len(v) > 1 {
		return 0, false
	}
	n := uint64(0)
	for i := range len(v) {
		if v[i] < '0' || v[i] > '9' {
			return 0, false
		}
		n = 10*n + uint64(v[i]-'0')
	}
	return n, true
}

func isHex(v string) bool {
	for i := range len(v) {
		if c := v[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// plan is the way to encode a type.
type plan struct {
	kind   kind
	typ    reflect.Type
	root   *field   // reusable field pointer for top-level values
	fields []*field // kindStruct
	elem   *field   // kindSlice, kindMap
}

type field struct {
	index int
	plan  *plan
}

type kind int

const (
	kindBool kind = iota
	kindInt
	kindFloat
	kindString
	kindTime
	kindStruct
	kindSlice
	kindMap // the key is a text
	kindAny
)

var plans sync.Map // reflect.Type: *plan

func planOf[T any]() *plan {
	t := reflect.TypeFor[T]()
	if p, ok := plans.Load(t); ok {
		return p.(*plan)
	}
	p, _ := plans.LoadOrStore(t, makePlan(t))
	return p.(*plan)
}

// makePlan panics for a type that a List cannot keep: a List then fails in
// the first test and not later.
func makePlan(t reflect.Type) *plan {
	return makePlanSeen(t, map[reflect.Type]bool{})
}

func makePlanSeen(t reflect.Type, seen map[reflect.Type]bool) *plan {
	if seen[t] {
		panic(fmt.Sprintf("compact: %s is recursive", t))
	}
	p := &plan{typ: t}
	p.root = &field{plan: p}
	switch t.Kind() {
	case reflect.Bool:
		p.kind = kindBool
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		p.kind = kindInt
	case reflect.Float32, reflect.Float64:
		p.kind = kindFloat
	case reflect.String:
		p.kind = kindString
	case reflect.Struct:
		if t == reflect.TypeFor[time.Time]() {
			p.kind = kindTime
			return p
		}
		if t.NumField() > 255 {
			panic(fmt.Sprintf("compact: %s has %d fields; max is 255", t, t.NumField()))
		}
		seen[t] = true
		defer delete(seen, t)
		p.kind = kindStruct
		for i := range t.NumField() {
			f := t.Field(i)
			if !f.IsExported() {
				panic(fmt.Sprintf("compact: %s has the field %s that is not exported", t, f.Name))
			}
			p.fields = append(p.fields, &field{index: i, plan: makePlanSeen(f.Type, seen)})
		}
	case reflect.Slice:
		seen[t] = true
		defer delete(seen, t)
		p.kind, p.elem = kindSlice, &field{plan: makePlanSeen(t.Elem(), seen)}
	case reflect.Map:
		if t.Key().Kind() != reflect.String {
			panic(fmt.Sprintf("compact: %s has a key that is not a text", t))
		}
		seen[t] = true
		defer delete(seen, t)
		p.kind, p.elem = kindMap, &field{plan: makePlanSeen(t.Elem(), seen)}
	case reflect.Interface:
		p.kind = kindAny
	default:
		panic(fmt.Sprintf("compact: no encoding for %s", t))
	}
	return p
}

func (s *Strings) encode(p *plan, v reflect.Value) string {
	var buf [1024]byte
	return string(s.value(buf[:0], p.root, v))
}

func (s *Strings) value(b []byte, f *field, v reflect.Value) []byte {
	p := f.plan
	switch p.kind {
	case kindBool:
		if v.Bool() {
			return append(b, 1)
		}
		return append(b, 0)
	case kindInt:
		return binary.AppendVarint(b, v.Int())
	case kindFloat:
		return appendFloat(b, v.Float())
	case kindString:
		return s.text(b, f, v.String())
	case kindTime:
		t := v.Interface().(time.Time)
		return binary.AppendUvarint(binary.AppendVarint(b, t.Unix()), uint64(t.Nanosecond()))
	case kindStruct:
		last := -1
		for _, f := range p.fields {
			x := v.Field(f.index)
			if x.IsZero() {
				continue
			}
			b = append(b, byte(f.index-last)) // a struct has less than 256 fields
			last = f.index
			b = s.value(b, f, x)
		}
		return append(b, 0)
	case kindSlice:
		b = binary.AppendUvarint(b, uint64(v.Len()))
		for i := range v.Len() {
			b = s.value(b, p.elem, v.Index(i))
		}
		return b
	case kindMap:
		b = binary.AppendUvarint(b, uint64(v.Len()))
		for it := v.MapRange(); it.Next(); {
			b = s.text(b, f, it.Key().String())
			b = s.value(b, p.elem, it.Value())
		}
		return b
	}
	return s.any(b, f, v.Interface())
}

// appendFloat keeps a value with at most 3 decimals in few bytes.
func appendFloat(b []byte, x float64) []byte {
	if n := math.Round(x * 1000); math.Abs(n) < 1<<50 && float64(int64(n))/1000 == x && !(x == 0 && math.Signbit(x)) {
		return binary.AppendVarint(append(b, 1), int64(n))
	}
	return binary.LittleEndian.AppendUint64(append(b, 0), math.Float64bits(x))
}

// The types of a value in an interface: those of a decoded JSON value, and the
// numbers of an event that this process made.
const (
	anyNil = iota
	anyFalse
	anyTrue
	anyFloat
	anyInt
	anyInt64
	anyString
	anyList
	anyMap
	anyStrings
)

func (s *Strings) any(b []byte, f *field, v any) []byte {
	switch x := v.(type) {
	case nil:
		return append(b, anyNil)
	case bool:
		if x {
			return append(b, anyTrue)
		}
		return append(b, anyFalse)
	case float64:
		return appendFloat(append(b, anyFloat), x)
	case int:
		return binary.AppendVarint(append(b, anyInt), int64(x))
	case int64:
		return binary.AppendVarint(append(b, anyInt64), x)
	case string:
		return s.text(append(b, anyString), f, x)
	case []any:
		b = binary.AppendUvarint(append(b, anyList), uint64(len(x)))
		for _, e := range x {
			b = s.any(b, f, e)
		}
		return b
	case []string:
		b = binary.AppendUvarint(append(b, anyStrings), uint64(len(x)))
		for _, e := range x {
			b = s.text(b, f, e)
		}
		return b
	case map[string]any:
		b = binary.AppendUvarint(append(b, anyMap), uint64(len(x)))
		for k, e := range x {
			b = s.any(s.text(b, f, k), f, e)
		}
		return b
	}
	return s.text(append(b, anyString), f, fmt.Sprint(v))
}

// reader decodes one row.
type reader struct {
	s *Strings
	b string
}

func (s *Strings) decode(p *plan, row string, v reflect.Value) {
	r := reader{s, row}
	r.value(p, v)
}

func (r *reader) uint() uint64 {
	x, shift := uint64(0), 0
	for i := range len(r.b) {
		c := r.b[i]
		x |= uint64(c&0x7f) << shift
		if c < 0x80 {
			r.b = r.b[i+1:]
			return x
		}
		shift += 7
	}
	panic("compact: a row ends too early")
}

func (r *reader) int() int64 {
	u := r.uint()
	return int64(u>>1) ^ -int64(u&1)
}

func (r *reader) bytes(n int) string {
	x := r.b[:n]
	r.b = r.b[n:]
	return x
}

func (r *reader) byte() byte { return r.bytes(1)[0] }

func (r *reader) float() float64 {
	if r.byte() == 1 {
		return float64(r.int()) / 1000
	}
	return math.Float64frombits(binary.LittleEndian.Uint64([]byte(r.bytes(8))))
}

func (r *reader) text() string {
	x := r.uint()
	switch n := x >> 2; x & 3 {
	case textID:
		return r.s.strs[n]
	case textNum:
		return strconv.FormatUint(n, 10)
	case textHex:
		return hex.EncodeToString([]byte(r.bytes(int(n))))
	default:
		return r.bytes(int(n))
	}
}

func (r *reader) value(p *plan, v reflect.Value) {
	switch p.kind {
	case kindBool:
		v.SetBool(r.byte() == 1)
	case kindInt:
		v.SetInt(r.int())
	case kindFloat:
		v.SetFloat(r.float())
	case kindString:
		v.SetString(r.text())
	case kindTime:
		sec := r.int()
		*v.Addr().Interface().(*time.Time) = time.Unix(sec, int64(r.uint())).UTC()
	case kindStruct:
		i := -1
		for {
			d := r.byte()
			if d == 0 {
				return
			}
			i += int(d)
			r.value(p.fields[i].plan, v.Field(i))
		}
	case kindSlice:
		n := int(r.uint())
		l := reflect.MakeSlice(p.typ, n, n)
		for i := range n {
			r.value(p.elem.plan, l.Index(i))
		}
		v.Set(l)
	case kindMap:
		n := int(r.uint())
		switch m := v.Addr().Interface().(type) { // the maps of a job fact, without reflect
		case *map[string]int64:
			*m = make(map[string]int64, n)
			for range n {
				k := r.text()
				(*m)[k] = r.int()
			}
			return
		case *map[string]float64:
			*m = make(map[string]float64, n)
			for range n {
				k := r.text()
				(*m)[k] = r.float()
			}
			return
		}
		m := reflect.MakeMapWithSize(p.typ, n)
		for range n {
			k := reflect.ValueOf(r.text()).Convert(p.typ.Key())
			e := reflect.New(p.typ.Elem()).Elem()
			r.value(p.elem.plan, e)
			m.SetMapIndex(k, e)
		}
		v.Set(m)
	case kindAny:
		if x := r.any(); x != nil {
			v.Set(reflect.ValueOf(x))
		}
	}
}

func (r *reader) any() any {
	switch r.byte() {
	case anyFalse:
		return false
	case anyTrue:
		return true
	case anyFloat:
		return r.float()
	case anyInt:
		return int(r.int())
	case anyInt64:
		return r.int()
	case anyString:
		return r.text()
	case anyList:
		out := make([]any, r.uint())
		for i := range out {
			out[i] = r.any()
		}
		return out
	case anyStrings:
		out := make([]string, r.uint())
		for i := range out {
			out[i] = r.text()
		}
		return out
	case anyMap:
		n := int(r.uint())
		out := make(map[string]any, n)
		for range n {
			k := r.text()
			out[k] = r.any()
		}
		return out
	}
	return nil
}
