package gobi

import (
	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
)

// Nulls under non-nullable nested fields.
//
// A struct field, a list's element or a map's key or item can be
// declared non-nullable just as a column can, and Parquet writes it
// REQUIRED: a null there has no representation and comes out as a
// zero value. What makes the nested case more than a null count is
// that a slot only matters while everything above it is present: the
// fields of a null struct and the elements of a null list are never
// written, and commonly hold nulls themselves. So the walk below
// carries, for each array, which of its slots are live.

// hasRequiredNested reports whether dt has a non-nullable field
// anywhere inside it.
func hasRequiredNested(dt arrow.DataType) bool {
	switch t := dt.(type) {
	case *arrow.StructType:
		for _, f := range t.Fields() {
			if !f.Nullable || hasRequiredNested(f.Type) {
				return true
			}
		}
	case *arrow.MapType:
		return true // a map's entries and keys are never nullable
	case *arrow.ListType:
		return !t.ElemField().Nullable || hasRequiredNested(t.Elem())
	case *arrow.LargeListType:
		return !t.ElemField().Nullable || hasRequiredNested(t.Elem())
	case *arrow.FixedSizeListType:
		return !t.ElemField().Nullable || hasRequiredNested(t.Elem())
	}
	return false
}

// nestedRequiredNull looks inside arr (a struct, list, large list,
// fixed-size list or map) for a null under a non-nullable field, and
// returns the dotted path of that field. live says which of arr's own
// slots count, nil meaning all of them.
func nestedRequiredNull(arr arrow.Array, path string, live []bool) (string, bool) {
	switch a := arr.(type) {
	case *array.Struct:
		childLive := live
		if a.NullN() > 0 {
			childLive = make([]bool, a.Len())
			for i := range childLive {
				childLive[i] = (live == nil || live[i]) && a.IsValid(i)
			}
		}
		st := a.DataType().(*arrow.StructType)
		for i := range a.NumField() {
			// Field(i) is already cut to the struct's own rows.
			if p, bad := requiredNullIn(a.Field(i), st.Field(i), path+"."+st.Field(i).Name, childLive); bad {
				return p, true
			}
		}
	case array.ListLike:
		lt, ok := a.DataType().(arrow.ListLikeType)
		switch a.DataType().ID() {
		case arrow.LIST, arrow.LARGE_LIST, arrow.FIXED_SIZE_LIST, arrow.MAP:
		default:
			ok = false // list views: their offsets aren't contiguous
		}
		if !ok || a.Len() == 0 {
			return "", false
		}
		// The elements this array uses are one contiguous run of the
		// child; look at that run only, not the whole child.
		lo, _ := a.ValueOffsets(0)
		_, hi := a.ValueOffsets(a.Len() - 1)
		if hi <= lo {
			return "", false
		}
		var childLive []bool
		if live != nil || a.NullN() > 0 {
			childLive = make([]bool, hi-lo)
			for i := range a.Len() {
				if (live != nil && !live[i]) || a.IsNull(i) {
					continue
				}
				start, end := a.ValueOffsets(i)
				for j := start; j < end; j++ {
					childLive[j-lo] = true
				}
			}
		}
		child := array.NewSlice(a.ListValues(), lo, hi)
		defer child.Release()
		elem := lt.ElemField()
		return requiredNullIn(child, elem, path+"."+elem.Name, childLive)
	}
	return "", false
}

// requiredNullIn checks one nested field's array: a live null in it
// when the field is non-nullable, then whatever is nested inside it.
func requiredNullIn(arr arrow.Array, field arrow.Field, path string, live []bool) (string, bool) {
	if !field.Nullable {
		deep := false
		if d, ok := arr.(*array.Dictionary); ok {
			deep = d.Dictionary().NullN() > 0 || d.Dictionary().DataType().ID() == arrow.DICTIONARY
		}
		if arr.NullN() > 0 || deep {
			for i := range arr.Len() {
				if (live == nil || live[i]) && isNullArr(arr, i) {
					return path, true
				}
			}
		}
	}
	if !hasRequiredNested(field.Type) {
		return "", false
	}
	return nestedRequiredNull(arr, path, live)
}
