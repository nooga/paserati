package checker

import (
	"bytes"
	"encoding/json"

	"github.com/nooga/paserati/pkg/types"
)

// jsonModuleType is the type tsc gives a JSON module's value
// (resolveJsonModule): the widened type of the document, with object keys in
// source order; nil when the document does not parse.
func jsonModuleType(content string) types.Type {
	dec := json.NewDecoder(bytes.NewReader([]byte(content)))
	dec.UseNumber()
	t, ok := jsonValueType(dec)
	if !ok {
		return nil
	}
	return t
}

func jsonValueType(dec *json.Decoder) (types.Type, bool) {
	tok, err := dec.Token()
	if err != nil {
		return nil, false
	}
	switch v := tok.(type) {
	case json.Delim:
		switch v {
		case '{':
			obj := types.NewObjectType()
			for dec.More() {
				key, err := dec.Token()
				if err != nil {
					return nil, false
				}
				name, _ := key.(string)
				t, ok := jsonValueType(dec)
				if !ok {
					return nil, false
				}
				obj.SetProperty(name, t)
			}
			if _, err := dec.Token(); err != nil {
				return nil, false
			}
			return obj, true
		case '[':
			var elems []types.Type
			for dec.More() {
				t, ok := jsonValueType(dec)
				if !ok {
					return nil, false
				}
				elems = append(elems, t)
			}
			if _, err := dec.Token(); err != nil {
				return nil, false
			}
			var elem types.Type = types.Never
			if len(elems) > 0 {
				elem = types.NewUnionType(elems...)
			}
			return &types.ArrayType{ElementType: elem}, true
		}
		return nil, false
	case string:
		return types.String, true
	case json.Number:
		return types.Number, true
	case bool:
		return types.Boolean, true
	case nil:
		return types.Null, true
	}
	return nil, false
}

// jsonImportType is what an import of a JSON module binds: the document for
// a default import, the document's property for a named one, and for a
// namespace import the document's properties with the document as default.
func jsonImportType(content, sourceName string, namespace bool) types.Type {
	doc := jsonModuleType(content)
	if doc == nil {
		return nil
	}
	obj, _ := doc.(*types.ObjectType)
	switch {
	case namespace:
		ns := types.NewObjectType()
		if obj != nil {
			for _, name := range obj.PropertyNames() {
				ns.SetProperty(name, obj.Props()[name])
			}
		}
		ns.SetProperty("default", doc)
		return ns
	case sourceName == "default":
		return doc
	case obj != nil:
		return obj.Props()[sourceName]
	}
	return nil
}
