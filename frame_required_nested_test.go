package gobi

import (
	"errors"
	"strings"
	"testing"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/bitutil"
	"github.com/apache/arrow-go/v18/arrow/memory"
)

// oneColumn is a single-column Frame around arr, which it takes over.
func oneColumn(t *testing.T, name string, nullable bool, arr arrow.Array) *Frame {
	t.Helper()
	field := arrow.Field{Name: name, Type: arr.DataType(), Nullable: nullable}
	ch := arrow.NewChunked(arr.DataType(), []arrow.Array{arr})
	arr.Release()
	col := arrow.NewColumn(field, ch)
	ch.Release()
	f, err := NewFrame(arrow.NewSchema([]arrow.Field{field}, nil), []arrow.Column{*col})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Release)
	return f
}

// validity is a bitmap buffer with the given slots valid.
func validity(valid ...bool) *memory.Buffer {
	buf := make([]byte, bitutil.BytesForBits(int64(len(valid))))
	for i, v := range valid {
		bitutil.SetBitTo(buf, i, v)
	}
	return memory.NewBufferBytes(buf)
}

func offsets32(v ...int32) *memory.Buffer {
	return memory.NewBufferBytes(arrow.Int32Traits.CastToBytes(v))
}

// strs is a string array; "" entries listed in nulls are null.
func strs(vals []string, nulls ...int) arrow.Array {
	b := array.NewStringBuilder(memory.DefaultAllocator)
	defer b.Release()
	for i, v := range vals {
		isNull := false
		for _, n := range nulls {
			isNull = isNull || n == i
		}
		if isNull {
			b.AppendNull()
		} else {
			b.Append(v)
		}
	}
	return b.NewArray()
}

// nested builds an array of type dt and length n over children, with
// the given validity (nil = all valid) and offsets (nil = none).
func nested(dt arrow.DataType, n int, valid, offsets *memory.Buffer, children ...arrow.Array) arrow.Array {
	bufs := []*memory.Buffer{valid}
	if offsets != nil {
		bufs = append(bufs, offsets)
	}
	data := make([]arrow.ArrayData, len(children))
	for i, c := range children {
		data[i] = c.Data()
		defer c.Release()
	}
	nulls := array.UnknownNullCount
	if valid == nil {
		nulls = 0
	}
	d := array.NewData(dt, n, bufs, data, nulls, 0)
	defer d.Release()
	return array.MakeFromData(d)
}

// TestCheckRequired_NestedFields — a null under a non-nullable nested
// field is reported, with the field's path; the same null where its
// parent is null, or outside the rows the frame holds, is not.
func TestCheckRequired_NestedFields(t *testing.T) {
	required := func(name string, dt arrow.DataType) arrow.Field { return arrow.Field{Name: name, Type: dt} }
	optional := func(name string, dt arrow.DataType) arrow.Field {
		return arrow.Field{Name: name, Type: dt, Nullable: true}
	}
	str := arrow.BinaryTypes.String
	dictType := &arrow.DictionaryType{IndexType: arrow.PrimitiveTypes.Int32, ValueType: str}
	// A dictionary array whose row 1 points at a null category: its
	// indices are all valid.
	nullCategory := func() arrow.Array {
		idx := array.NewInt32Builder(memory.DefaultAllocator)
		defer idx.Release()
		idx.AppendValues([]int32{0, 1, 0}, nil)
		indices, values := idx.NewArray(), strs([]string{"x", ""}, 1)
		defer indices.Release()
		defer values.Release()
		return array.NewDictionaryArray(dictType, indices, values)
	}
	xNullX := func() arrow.Array { return strs([]string{"x", "", "x"}, 1) }
	structOf := func(f arrow.Field) arrow.DataType { return arrow.StructOf(f) }
	requiredItems := arrow.MapOfFields(required("key", str), required("value", str))

	for _, tc := range []struct {
		name string
		arr  arrow.Array
		want string // path of the offending field, "" for none
	}{
		{"struct, required field null",
			nested(structOf(required("v", str)), 3, nil, nil, xNullX()), "c.v"},
		{"struct, optional field null",
			nested(structOf(optional("v", str)), 3, nil, nil, xNullX()), ""},
		{"struct, required field null under a null struct",
			nested(structOf(required("v", str)), 3, validity(true, false, true), nil, xNullX()), ""},
		{"struct, required dictionary field pointing at a null category",
			nested(structOf(required("v", dictType)), 3, nil, nil, nullCategory()), "c.v"},
		{"struct, the same under a null struct",
			nested(structOf(required("v", dictType)), 3, validity(true, false, true), nil, nullCategory()), ""},
		{"struct, optional dictionary field pointing at a null category",
			nested(structOf(optional("v", dictType)), 3, nil, nil, nullCategory()), ""},
		{"list, required element null",
			nested(arrow.ListOfField(required("item", str)), 3, nil, offsets32(0, 1, 2, 3), xNullX()), "c.item"},
		{"list, required element null inside a null list",
			nested(arrow.ListOfField(required("item", str)), 3, validity(true, false, true), offsets32(0, 1, 2, 3), xNullX()), ""},
		{"list, required element null that no list uses",
			nested(arrow.ListOfField(required("item", str)), 2, nil, offsets32(0, 1, 1), xNullX()), ""},
		{"list, optional element null",
			nested(arrow.ListOfField(optional("item", str)), 3, nil, offsets32(0, 1, 2, 3), xNullX()), ""},
		{"fixed-size list, required element null",
			nested(arrow.FixedSizeListOfField(1, required("item", str)), 3, nil, nil, xNullX()), "c.item"},
		{"fixed-size list, the same in a null list",
			nested(arrow.FixedSizeListOfField(1, required("item", str)), 3, validity(true, false, true), nil, xNullX()), ""},
		// (A null map key can't be built: Arrow rejects the array.)
		{"map, required item null",
			nested(requiredItems, 3, nil, offsets32(0, 1, 2, 3),
				nested(requiredItems.Elem(), 3, nil, nil, strs([]string{"a", "b", "c"}), xNullX())), "c.entries.value"},
		{"map, the same in a null map",
			nested(requiredItems, 3, validity(true, false, true), offsets32(0, 1, 2, 3),
				nested(requiredItems.Elem(), 3, nil, nil, strs([]string{"a", "b", "c"}), xNullX())), ""},
		{"map, null item",
			nested(arrow.MapOf(str, str), 3, nil, offsets32(0, 1, 2, 3),
				nested(arrow.MapOf(str, str).Elem(), 3, nil, nil, strs([]string{"a", "b", "c"}), xNullX())), ""},
		{"list of structs, required field null two levels down",
			nested(arrow.ListOfField(optional("item", structOf(required("v", str)))), 3, nil, offsets32(0, 1, 2, 3),
				nested(structOf(required("v", str)), 3, nil, nil, xNullX())), "c.item.v"},
		{"list of structs, the same where the struct is null",
			nested(arrow.ListOfField(optional("item", structOf(required("v", str)))), 3, nil, offsets32(0, 1, 2, 3),
				nested(structOf(required("v", str)), 3, validity(true, false, true), nil, xNullX())), ""},
		{"struct holding a required struct that is null",
			nested(structOf(required("in", structOf(optional("v", str)))), 3, nil, nil,
				nested(structOf(optional("v", str)), 3, validity(true, false, true), nil, xNullX())), "c.in"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := oneColumn(t, "c", true, tc.arr)
			err := f.CheckRequired()
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("err = %v, want none", err)
			case tc.want != "" && (!errors.Is(err, ErrNullInRequired) || !strings.Contains(err.Error(), `"`+tc.want+`"`)):
				t.Errorf("err = %v, want ErrNullInRequired naming %q", err, tc.want)
			}
			if tc.want == "" {
				return
			}
			// The null is in row 1. Rows 0 and 2 on their own are
			// fine, and so is the column with row 1 null.
			for _, row := range []int{0, 2} {
				s, err := f.Slice(row, 1)
				if err != nil {
					t.Fatal(err)
				}
				if err := s.CheckRequired(); err != nil {
					t.Errorf("row %d alone: err = %v, want none", row, err)
				}
				s.Release()
			}
		})
	}
}
