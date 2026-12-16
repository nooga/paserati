package checker

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/nooga/paserati/pkg/nodemodules"
	"github.com/nooga/paserati/pkg/parser"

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
	return jsonImportTypeFor(content, sourceName, namespace, false)
}

// jsonImportTypeFor is jsonImportType; esm marks an importing file of
// ECMAScript format under node16 rules, whose namespace import of a JSON
// module has the document as its default only.
func jsonImportTypeFor(content, sourceName string, namespace, esm bool) types.Type {
	doc := jsonModuleType(content)
	if doc == nil {
		return nil
	}
	obj, _ := doc.(*types.ObjectType)
	switch {
	case namespace:
		ns := types.NewObjectType()
		if obj != nil && !esm {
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

// checkJSONImport applies node16's rules for an ECMAScript-format file
// importing a JSON module: the import needs a type: "json" attribute
// (TS1543, from node18 on) and may not be a named import (TS1544).
func (c *Checker) checkJSONImport(node *parser.ImportDeclaration, spec string) {
	if !c.nodeModuleResolution || c.moduleLoader == nil || node.Source == nil {
		return
	}
	from := c.currentFilePath()
	if from == "" || !nodemodules.IsESMFile(from) {
		return
	}
	rec := c.moduleLoader.GetModule(spec, from)
	if rec == nil || !rec.IsJSON {
		return
	}
	kind := c.effectiveModuleKind()
	if !node.IsTypeOnly && kind != "node16" && node.Attributes["type"] != "json" {
		c.addErrorWithCode(node.Source, "TS1543", fmt.Sprintf("Importing a JSON file into an ECMAScript module requires a 'type: \"json\"' import attribute when 'module' is set to '%s'.", tscModuleName(kind)))
	}
	for _, s := range node.Specifiers {
		if named, ok := s.(*parser.ImportNamedSpecifier); ok && named.Imported != nil && named.Imported.Value != "default" {
			c.addErrorWithCode(named.Imported, "TS1544", fmt.Sprintf("Named imports from a JSON file into an ECMAScript module are not allowed when 'module' is set to '%s'.", tscModuleName(kind)))
		}
	}
}

// tscModuleName is how tsc spells a --module value in messages.
func tscModuleName(kind string) string {
	switch kind {
	case "node16":
		return "Node16"
	case "node18":
		return "Node18"
	case "node20":
		return "Node20"
	case "nodenext":
		return "NodeNext"
	}
	return kind
}
