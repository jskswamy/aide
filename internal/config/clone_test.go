package config

import (
	"errors"
	"fmt"
	"reflect"
	"testing"
)

func TestConfigClone_NilAndEmpty(t *testing.T) {
	var nilCfg *Config
	if got := nilCfg.Clone(); got != nil {
		t.Fatalf("(*Config)(nil).Clone() = %#v, want nil", got)
	}

	empty := &Config{}
	cp := empty.Clone()
	if cp == empty {
		t.Fatal("Clone() returned same *Config pointer")
	}
	if !configDeepEqual(empty, cp) {
		t.Fatalf("empty.Clone() = %#v, want %#v", cp, empty)
	}
}

func TestConfigClone_PreservesUnexportedFields(t *testing.T) {
	sentinel := errors.New("boom")
	orig := FailedLoad(sentinel)
	orig.Plugins = PluginMap{
		"owner/repo":  PluginEntryMarketplace([]string{"p1", "p2"}),
		"direct-tool": PluginEntryURLDirect("https://example.com/tool"),
		"owner/empty": PluginEntryDeclareOnly(),
	}

	cp := orig.Clone()
	if !errors.Is(cp.loadErr, sentinel) {
		t.Fatalf("clone.loadErr = %v, want %v", cp.loadErr, sentinel)
	}
	if err := ValidateForWrite(cp, ""); !errors.Is(err, ErrConfigNotLoaded) || !errors.Is(err, sentinel) {
		t.Fatalf("ValidateForWrite(clone) = %v, want ErrConfigNotLoaded wrapping sentinel", err)
	}
	for k, want := range orig.Plugins {
		got := cp.Plugins[k]
		if got.Shape() != want.Shape() {
			t.Errorf("Plugins[%q].Shape() = %v, want %v", k, got.Shape(), want.Shape())
		}
	}
	cp.Plugins["owner/repo"].Plugins[0] = "mutated"
	if orig.Plugins["owner/repo"].Plugins[0] != "p1" {
		t.Errorf("mutating clone Plugins slice mutated original: %v", orig.Plugins["owner/repo"].Plugins)
	}
}

func TestConfigClone_DeepCopyNoSharedMutableState(t *testing.T) {
	orig := &Config{}
	populateValue(t, reflect.ValueOf(orig).Elem(), "Config")
	orig.loadErr = errors.New("unexported-load-err")
	orig.ProjectConfigErr = errors.New("project-config-err")
	// Set explicit distinct PluginEntry shapes including unexported shape field.
	orig.Plugins["direct"] = PluginEntryURLDirect("https://example.com/direct")
	orig.Plugins["declare"] = PluginEntryDeclareOnly()
	if ctx, ok := orig.Contexts["k"]; ok && ctx.Plugins != nil {
		ctx.Plugins.Extra["direct"] = PluginEntryURLDirect("https://example.com/ctx-direct")
		ctx.Plugins.Extra["declare"] = PluginEntryDeclareOnly()
		orig.Contexts["k"] = ctx
	}

	// Verify every exported field on Config was populated (guards against newly
	// added Config fields silently staying zero in this test).
	assertNoZeroExportedFields(t, reflect.ValueOf(orig).Elem(), "Config")

	cp := orig.Clone()
	if !configDeepEqual(orig, cp) {
		t.Fatalf("orig.Clone() not DeepEqual to orig")
	}

	// Verify zero shared backing memory for every pointer, map, and slice.
	assertNoSharedMutableMemory(t, reflect.ValueOf(orig), reflect.ValueOf(cp), "Config")

	// Take a second snapshot to verify orig stays 100% unchanged after mutating cp.
	baseline := orig.Clone()
	mutateValue(t, reflect.ValueOf(cp).Elem(), "Config")

	if configDeepEqual(orig, cp) {
		t.Fatal("mutated clone unexpectedly still equals original")
	}
	if !configDeepEqual(orig, baseline) {
		t.Fatal("mutating clone modified original Config")
	}
}

func TestContextClone_DeepCopyNoSharedMutableState(t *testing.T) {
	var orig Context
	populateValue(t, reflect.ValueOf(&orig).Elem(), "Context")
	assertNoZeroExportedFields(t, reflect.ValueOf(&orig).Elem(), "Context")

	cp := orig.Clone()
	if !reflect.DeepEqual(orig, cp) {
		t.Fatalf("Context.Clone() not DeepEqual to original")
	}
	assertNoSharedMutableMemory(t, reflect.ValueOf(orig), reflect.ValueOf(cp), "Context")

	baseline := orig.Clone()
	mutateValue(t, reflect.ValueOf(&cp).Elem(), "Context")

	if reflect.DeepEqual(orig, cp) {
		t.Fatal("mutated Context clone unexpectedly still equals original")
	}
	if !reflect.DeepEqual(orig, baseline) {
		t.Fatal("mutating Context clone modified original")
	}
}

// populateValue recursively populates every exported field of v with non-zero
// values so reflection-based clone tests exercise all maps, slices, and pointers.
func populateValue(t *testing.T, v reflect.Value, path string) {
	t.Helper()
	switch v.Kind() {
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(42)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(7)
	case reflect.String:
		v.SetString("val-" + path)
	case reflect.Interface:
		// Interfaces (error) are set explicitly by caller where needed.
	case reflect.Pointer:
		elem := reflect.New(v.Type().Elem())
		populateValue(t, elem.Elem(), path)
		v.Set(elem)
	case reflect.Slice:
		s := reflect.MakeSlice(v.Type(), 2, 2)
		for i := 0; i < 2; i++ {
			populateValue(t, s.Index(i), fmt.Sprintf("%s[%d]", path, i))
		}
		v.Set(s)
	case reflect.Map:
		m := reflect.MakeMapWithSize(v.Type(), 1)
		k := reflect.New(v.Type().Key()).Elem()
		if k.Kind() == reflect.String {
			k.SetString("k")
		} else {
			populateValue(t, k, path+".key")
		}
		val := reflect.New(v.Type().Elem()).Elem()
		populateValue(t, val, path+"[k]")
		m.SetMapIndex(k, val)
		v.Set(m)
	case reflect.Struct:
		typ := v.Type()
		for i := 0; i < v.NumField(); i++ {
			f := typ.Field(i)
			if !f.IsExported() {
				continue
			}
			populateValue(t, v.Field(i), path+"."+f.Name)
		}
	default:
		t.Fatalf("populateValue: unsupported kind %s at %s", v.Kind(), path)
	}
}

// assertNoZeroExportedFields fails if any exported field on struct v is zero.
func assertNoZeroExportedFields(t *testing.T, v reflect.Value, path string) {
	t.Helper()
	typ := v.Type()
	for i := 0; i < v.NumField(); i++ {
		f := typ.Field(i)
		if !f.IsExported() {
			continue
		}
		if v.Field(i).IsZero() {
			t.Errorf("field %s.%s was not populated", path, f.Name)
		}
	}
}

// assertNoSharedMutableMemory verifies recursively that no non-nil pointer,
// map, or non-empty slice shares backing memory between a and b.
func assertNoSharedMutableMemory(t *testing.T, a, b reflect.Value, path string) {
	t.Helper()
	if !a.IsValid() || !b.IsValid() {
		return
	}
	switch a.Kind() {
	case reflect.Pointer:
		if a.IsNil() || b.IsNil() {
			return
		}
		if a.Pointer() == b.Pointer() {
			t.Errorf("%s: shared pointer address %#x", path, a.Pointer())
			return
		}
		assertNoSharedMutableMemory(t, a.Elem(), b.Elem(), path)
	case reflect.Map:
		if a.IsNil() || b.IsNil() {
			return
		}
		if a.Pointer() == b.Pointer() {
			t.Errorf("%s: shared map header %#x", path, a.Pointer())
			return
		}
		for _, k := range a.MapKeys() {
			assertNoSharedMutableMemory(t, a.MapIndex(k), b.MapIndex(k), fmt.Sprintf("%s[%v]", path, k))
		}
	case reflect.Slice:
		if a.IsNil() || b.IsNil() || a.Len() == 0 {
			return
		}
		if a.Pointer() == b.Pointer() {
			t.Errorf("%s: shared slice backing array %#x", path, a.Pointer())
			return
		}
		for i := 0; i < a.Len() && i < b.Len(); i++ {
			assertNoSharedMutableMemory(t, a.Index(i), b.Index(i), fmt.Sprintf("%s[%d]", path, i))
		}
	case reflect.Struct:
		typ := a.Type()
		for i := 0; i < a.NumField(); i++ {
			assertNoSharedMutableMemory(t, a.Field(i), b.Field(i), path+"."+typ.Field(i).Name)
		}
	default:
		// Scalars and interfaces have no mutable backing memory to share.
	}
}

// configDeepEqual compares two Config values deeply (including unexported fields)
// via boxed any values so govet's deepequalerrors check does not flag Config's
// error fields.
func configDeepEqual(a, b *Config) bool {
	var xa, xb any = a, b
	return reflect.DeepEqual(xa, xb)
}

// mutateValue recursively mutates every mutable field in v in place.
func mutateValue(t *testing.T, v reflect.Value, path string) {
	t.Helper()
	switch v.Kind() {
	case reflect.Bool:
		v.SetBool(!v.Bool())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(v.Int() + 1)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(v.Uint() + 1)
	case reflect.String:
		v.SetString(v.String() + "-mutated")
	case reflect.Interface:
		// Leave interfaces alone.
	case reflect.Pointer:
		if !v.IsNil() {
			mutateValue(t, v.Elem(), path)
		}
	case reflect.Slice:
		for i := 0; i < v.Len(); i++ {
			mutateValue(t, v.Index(i), fmt.Sprintf("%s[%d]", path, i))
		}
	case reflect.Map:
		if v.IsNil() {
			return
		}
		for _, k := range v.MapKeys() {
			elem := reflect.New(v.Type().Elem()).Elem()
			elem.Set(v.MapIndex(k))
			mutateValue(t, elem, fmt.Sprintf("%s[%v]", path, k))
			v.SetMapIndex(k, elem)
		}
		extraKey := reflect.New(v.Type().Key()).Elem()
		if extraKey.Kind() == reflect.String {
			extraKey.SetString("added-key")
			extraVal := reflect.New(v.Type().Elem()).Elem()
			v.SetMapIndex(extraKey, extraVal)
		}
	case reflect.Struct:
		typ := v.Type()
		for i := 0; i < v.NumField(); i++ {
			f := typ.Field(i)
			if !f.IsExported() {
				continue
			}
			mutateValue(t, v.Field(i), path+"."+f.Name)
		}
	default:
		t.Fatalf("mutateValue: unsupported kind %s at %s", v.Kind(), path)
	}
}
