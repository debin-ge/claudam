package resources

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
)

// Strict decoding (02 §1.2): unknown fields and missing fields are both
// rejected, each with its own code. Every field is required unless its
// struct tag carries `claudam:"optional"`. A JSON null counts as missing.

// DecodeStrict decodes b into out (a pointer to a struct) strictly.
func DecodeStrict(b []byte, out any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var generic any
	if err := dec.Decode(&generic); err != nil {
		return Errf(CodeSchemaInvalidValue, "invalid JSON: %v", err)
	}
	if dec.More() {
		return Errf(CodeSchemaInvalidValue, "trailing data after JSON value")
	}
	rt := reflect.TypeOf(out)
	if rt.Kind() != reflect.Pointer {
		return fmt.Errorf("DecodeStrict: out must be a pointer")
	}
	if err := checkShape(rt.Elem(), generic, ""); err != nil {
		return err
	}
	if err := checkNoFloats(generic, ""); err != nil {
		return err
	}
	if err := json.Unmarshal(b, out); err != nil {
		return Errf(CodeSchemaInvalidValue, "%v", err)
	}
	return nil
}

func checkNoFloats(v any, path string) error {
	switch t := v.(type) {
	case json.Number:
		if strings.ContainsAny(t.String(), ".eE") {
			return Errf(CodeSchemaInvalidValue, "%s: floating point numbers are not allowed", pathOrRoot(path)).WithDetail("field", path)
		}
	case []any:
		for i, e := range t {
			if err := checkNoFloats(e, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	case map[string]any:
		for k, e := range t {
			if err := checkNoFloats(e, joinPath(path, k)); err != nil {
				return err
			}
		}
	}
	return nil
}

type fieldInfo struct {
	name     string
	optional bool
	typ      reflect.Type
}

func structFields(t reflect.Type) []fieldInfo {
	var out []fieldInfo
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if f.Anonymous && name == "" {
			ft := f.Type
			if ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			out = append(out, structFields(ft)...)
			continue
		}
		if name == "" {
			name = f.Name
		}
		out = append(out, fieldInfo{name: name, optional: f.Tag.Get("claudam") == "optional", typ: f.Type})
	}
	return out
}

var rawMessageType = reflect.TypeOf(json.RawMessage(nil))

func checkShape(t reflect.Type, v any, path string) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == rawMessageType || t.Kind() == reflect.Interface {
		return nil
	}
	switch t.Kind() {
	case reflect.Struct:
		obj, ok := v.(map[string]any)
		if !ok {
			return Errf(CodeSchemaInvalidValue, "%s: expected an object", pathOrRoot(path)).WithDetail("field", path)
		}
		fields := structFields(t)
		known := make(map[string]fieldInfo, len(fields))
		for _, f := range fields {
			known[f.name] = f
		}
		for k := range obj {
			if _, ok := known[k]; !ok {
				return Errf(CodeSchemaUnknownField, "%s: unknown field", joinPath(path, k)).WithDetail("field", joinPath(path, k))
			}
		}
		for _, f := range fields {
			val, present := obj[f.name]
			if !present || val == nil {
				if f.optional {
					continue
				}
				return Errf(CodeSchemaMissingField, "%s: missing field", joinPath(path, f.name)).WithDetail("field", joinPath(path, f.name))
			}
			if err := checkShape(f.typ, val, joinPath(path, f.name)); err != nil {
				return err
			}
		}
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 {
			return nil
		}
		arr, ok := v.([]any)
		if !ok {
			return Errf(CodeSchemaInvalidValue, "%s: expected an array", pathOrRoot(path)).WithDetail("field", path)
		}
		for i, e := range arr {
			if err := checkShape(t.Elem(), e, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	case reflect.Map:
		obj, ok := v.(map[string]any)
		if !ok {
			return Errf(CodeSchemaInvalidValue, "%s: expected an object", pathOrRoot(path)).WithDetail("field", path)
		}
		for k, e := range obj {
			if err := checkShape(t.Elem(), e, joinPath(path, k)); err != nil {
				return err
			}
		}
	case reflect.String:
		if _, ok := v.(string); !ok {
			return Errf(CodeSchemaInvalidValue, "%s: expected a string", pathOrRoot(path)).WithDetail("field", path)
		}
	case reflect.Bool:
		if _, ok := v.(bool); !ok {
			return Errf(CodeSchemaInvalidValue, "%s: expected a boolean", pathOrRoot(path)).WithDetail("field", path)
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		if _, ok := v.(json.Number); !ok {
			return Errf(CodeSchemaInvalidValue, "%s: expected an integer", pathOrRoot(path)).WithDetail("field", path)
		}
	}
	return nil
}
