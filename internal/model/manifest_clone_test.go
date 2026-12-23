package model

import (
	"reflect"
	"testing"
	"time"
)

// TestManifestCloneSharesNothing fills every field of a manifest, so a field
// added later that Clone does not copy fails here.
func TestManifestCloneSharesNothing(t *testing.T) {
	var m Manifest
	fill(t, reflect.ValueOf(&m).Elem(), "Manifest")
	clone := m.Clone()
	if !reflect.DeepEqual(m, clone) {
		t.Fatalf("clone differs:\n%+v\n%+v", m, clone)
	}
	assertUnshared(t, reflect.ValueOf(m), reflect.ValueOf(clone), "Manifest")
	if empty := (Manifest{Labels: []string{}}).Clone(); !reflect.DeepEqual(empty, Manifest{Labels: []string{}}) {
		t.Fatalf("empty clone differs: %+v", empty)
	}
}

func fill(t *testing.T, v reflect.Value, path string) {
	t.Helper()
	if v.Type() == reflect.TypeFor[time.Time]() {
		v.Set(reflect.ValueOf(time.Unix(1, 0).UTC()))
		return
	}
	switch v.Kind() {
	case reflect.Struct:
		for i := range v.NumField() {
			fill(t, v.Field(i), path+"."+v.Type().Field(i).Name)
		}
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(t, v.Elem(), path)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fill(t, v.Index(0), path+"[]")
	case reflect.Map:
		key, value := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		fill(t, key, path+" key")
		fill(t, value, path+" value")
		v.Set(reflect.MakeMap(v.Type()))
		v.SetMapIndex(key, value)
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int32, reflect.Int64:
		v.SetInt(1)
	case reflect.Uint8, reflect.Uint32, reflect.Uint64:
		v.SetUint(1)
	default:
		t.Fatalf("%s: teach this test to fill %s", path, v.Type())
	}
}

func assertUnshared(t *testing.T, a, b reflect.Value, path string) {
	t.Helper()
	if a.Type() == reflect.TypeFor[time.Time]() {
		return
	}
	switch a.Kind() {
	case reflect.Struct:
		for i := range a.NumField() {
			assertUnshared(t, a.Field(i), b.Field(i), path+"."+a.Type().Field(i).Name)
		}
	case reflect.Pointer:
		if a.Pointer() == b.Pointer() {
			t.Errorf("%s is shared with the clone", path)
		}
		assertUnshared(t, a.Elem(), b.Elem(), path)
	case reflect.Slice:
		if a.Pointer() == b.Pointer() {
			t.Errorf("%s is shared with the clone", path)
		}
		assertUnshared(t, a.Index(0), b.Index(0), path+"[]")
	case reflect.Map:
		if a.Pointer() == b.Pointer() {
			t.Errorf("%s is shared with the clone", path)
		}
		for _, key := range a.MapKeys() {
			assertUnshared(t, a.MapIndex(key), b.MapIndex(key), path+" value")
		}
	}
}
