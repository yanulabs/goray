package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

// argumentAliases maps canonical schema properties to the legacy parameter
// names that tool handlers still accept. Aliases are validated against the
// canonical property schema so a wrong-typed legacy name cannot slip through.
var argumentAliases = map[string][]string{
	"query":          {"symbol_id", "symbol", "id"},
	"symbol_id":      {"symbol", "query", "id"},
	"symbol_ids":     {"ids"},
	"package":        {"pkg_path", "pkg", "root"},
	"package_prefix": {"package", "pkg_path", "pkg", "root"},
	"module":         {"module_name", "mod"},
}

// ValidateArguments checks tool arguments against the advertised input schema.
// It supports the JSON Schema subset used by the registered tools: type,
// properties, required, enum, minimum, maximum, items, maxItems, and
// additionalProperties. Unknown keys are rejected unless the schema leaves the
// object open.
func ValidateArguments(schema map[string]any, args map[string]any) error {
	if schema == nil {
		return nil
	}
	return validateSchemaValue("arguments", schema, args)
}

func validateSchemaValue(name string, schema map[string]any, value any) error {
	if schema == nil {
		return nil
	}
	types := schemaTypeNames(schema)
	if len(types) > 0 && !matchesAnyType(types, value) {
		return fmt.Errorf("parameter %q must be %s, got %s", name, describeTypes(types), describeValue(value))
	}
	var problems []error
	if values, ok := schemaEnum(schema); ok && !enumContains(values, value) {
		problems = append(problems, fmt.Errorf("parameter %q must be one of: %s (got %s)", name, enumList(values), describeValue(value)))
	}
	if object, ok := objectValue(value); ok {
		problems = append(problems, validateSchemaObject(schema, object))
	} else if items, ok := arrayValue(value); ok {
		problems = append(problems, validateSchemaArray(name, schema, items))
	} else if number, ok := numericValue(value); ok {
		problems = append(problems, validateNumberBounds(name, schema, number))
	}
	return errors.Join(problems...)
}

func validateSchemaObject(schema map[string]any, object map[string]any) error {
	rawProperties, hasProperties := schema["properties"]
	properties, _ := rawProperties.(map[string]any)
	if properties == nil {
		properties = map[string]any{}
	}

	additional, hasAdditional := schema["additionalProperties"]
	additionalSchema, additionalIsSchema := additional.(map[string]any)
	allowAdditional := false
	if flag, ok := additional.(bool); ok {
		allowAdditional = flag
	}

	var problems []error
	for _, key := range sortedObjectKeys(object) {
		propertySchema, known := lookupSchemaProperty(properties, key)
		if known {
			problems = append(problems, validateSchemaValue(key, propertySchema, object[key]))
			continue
		}
		switch {
		case allowAdditional:
			continue
		case additionalIsSchema:
			problems = append(problems, validateSchemaValue(key, additionalSchema, object[key]))
		case hasAdditional:
			problems = append(problems, unknownParameterError(key, properties))
		case hasProperties:
			problems = append(problems, unknownParameterError(key, properties))
		default:
			// An object schema without properties is an opaque payload, such as
			// a client-generated summary. Its member names are not constrained.
		}
	}

	for _, required := range stringSlice(schema["required"]) {
		if !hasArgument(object, required) {
			problems = append(problems, fmt.Errorf("missing required parameter %q", required))
		}
	}
	return errors.Join(problems...)
}

func validateSchemaArray(name string, schema map[string]any, items []any) error {
	var problems []error
	if maximum, ok := intValue(schema["maxItems"]); ok && len(items) > maximum {
		problems = append(problems, fmt.Errorf("parameter %q must contain at most %d items (got %d)", name, maximum, len(items)))
	}
	if minimum, ok := intValue(schema["minItems"]); ok && len(items) < minimum {
		problems = append(problems, fmt.Errorf("parameter %q must contain at least %d items (got %d)", name, minimum, len(items)))
	}
	itemSchema, _ := schema["items"].(map[string]any)
	if itemSchema != nil {
		for i, item := range items {
			problems = append(problems, validateSchemaValue(fmt.Sprintf("%s[%d]", name, i), itemSchema, item))
		}
	}
	return errors.Join(problems...)
}

func validateNumberBounds(name string, schema map[string]any, number float64) error {
	if minimum, ok := numericValue(schema["minimum"]); ok && number < minimum {
		return fmt.Errorf("parameter %q must be >= %s (got %s)", name, formatNumber(minimum), formatNumber(number))
	}
	if maximum, ok := numericValue(schema["maximum"]); ok && number > maximum {
		return fmt.Errorf("parameter %q must be <= %s (got %s)", name, formatNumber(maximum), formatNumber(number))
	}
	return nil
}

func hasArgument(object map[string]any, canonical string) bool {
	if _, ok := object[canonical]; ok {
		return true
	}
	for _, alias := range argumentAliases[canonical] {
		if _, ok := object[alias]; ok {
			return true
		}
	}
	return false
}

func lookupSchemaProperty(properties map[string]any, key string) (map[string]any, bool) {
	if raw, ok := properties[key]; ok {
		schema, _ := raw.(map[string]any)
		return schema, true
	}
	canonicalNames := make([]string, 0, len(argumentAliases))
	for canonical := range argumentAliases {
		canonicalNames = append(canonicalNames, canonical)
	}
	sort.Strings(canonicalNames)
	for _, canonical := range canonicalNames {
		if _, ok := properties[canonical]; !ok {
			continue
		}
		for _, alias := range argumentAliases[canonical] {
			if alias == key {
				schema, _ := properties[canonical].(map[string]any)
				return schema, true
			}
		}
	}
	return nil, false
}

func schemaTypeNames(schema map[string]any) []string {
	switch value := schema["type"].(type) {
	case string:
		return []string{value}
	case []string:
		return value
	case []any:
		out := make([]string, 0, len(value))
		for _, item := range value {
			if name, ok := item.(string); ok {
				out = append(out, name)
			}
		}
		return out
	default:
		return nil
	}
}

func matchesAnyType(types []string, value any) bool {
	for _, name := range types {
		if matchesType(name, value) {
			return true
		}
	}
	return false
}

func matchesType(name string, value any) bool {
	switch name {
	case "object":
		_, ok := objectValue(value)
		return ok
	case "array":
		_, ok := arrayValue(value)
		return ok
	case "string":
		_, ok := value.(string)
		return ok
	case "boolean":
		_, ok := value.(bool)
		return ok
	case "integer":
		_, ok := integerValue(value)
		return ok
	case "number":
		_, ok := numericValue(value)
		return ok
	case "null":
		return value == nil
	default:
		return true
	}
}

func objectValue(value any) (map[string]any, bool) {
	object, ok := value.(map[string]any)
	return object, ok
}

func arrayValue(value any) ([]any, bool) {
	if items, ok := value.([]any); ok {
		return items, true
	}
	rv := reflect.ValueOf(value)
	if !rv.IsValid() || (rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array) {
		return nil, false
	}
	items := make([]any, rv.Len())
	for i := range items {
		items[i] = rv.Index(i).Interface()
	}
	return items, true
}

func numericValue(value any) (float64, bool) {
	if number, ok := value.(json.Number); ok {
		parsed, err := number.Float64()
		return parsed, err == nil
	}
	rv := reflect.ValueOf(value)
	if !rv.IsValid() {
		return 0, false
	}
	//nolint:exhaustive // Only numeric kinds can be converted to float64.
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return float64(rv.Int()), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return float64(rv.Uint()), true
	case reflect.Float32, reflect.Float64:
		number := rv.Float()
		return number, !math.IsNaN(number) && !math.IsInf(number, 0)
	default:
		return 0, false
	}
}

func integerValue(value any) (float64, bool) {
	number, ok := numericValue(value)
	if !ok || math.Trunc(number) != number {
		return 0, false
	}
	return number, true
}

func intValue(value any) (int, bool) {
	number, ok := integerValue(value)
	if !ok {
		return 0, false
	}
	return int(number), true
}

func schemaEnum(schema map[string]any) ([]any, bool) {
	raw, ok := schema["enum"]
	if !ok {
		return nil, false
	}
	switch values := raw.(type) {
	case []string:
		out := make([]any, len(values))
		for i, value := range values {
			out[i] = value
		}
		return out, true
	case []any:
		return values, true
	default:
		return nil, false
	}
}

func enumContains(values []any, value any) bool {
	for _, allowed := range values {
		if reflect.DeepEqual(allowed, value) {
			return true
		}
	}
	return false
}

func enumList(values []any) string {
	parts := make([]string, len(values))
	for i, value := range values {
		parts[i] = fmt.Sprint(value)
	}
	return strings.Join(parts, ", ")
}

func stringSlice(value any) []string {
	switch values := value.(type) {
	case []string:
		return values
	case []any:
		out := make([]string, 0, len(values))
		for _, item := range values {
			if text, ok := item.(string); ok {
				out = append(out, text)
			}
		}
		return out
	default:
		return nil
	}
}

func sortedObjectKeys(object map[string]any) []string {
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func unknownParameterError(key string, properties map[string]any) error {
	allowed := sortedObjectKeys(properties)
	if len(allowed) == 0 {
		return fmt.Errorf("unknown parameter %q", key)
	}
	return fmt.Errorf("unknown parameter %q; allowed: %s", key, strings.Join(allowed, ", "))
}

func describeTypes(types []string) string {
	if len(types) == 1 {
		return article(types[0]) + types[0]
	}
	parts := make([]string, len(types))
	for i, name := range types {
		parts[i] = article(name) + name
	}
	return "one of " + strings.Join(parts, ", ")
}

func article(name string) string {
	switch name {
	case "integer", "object", "array":
		return "an "
	default:
		return "a "
	}
}

func describeValue(value any) string {
	kind := valueTypeName(value)
	encoded, err := json.Marshal(value)
	if err != nil || string(encoded) == "null" {
		return kind
	}
	return kind + " (" + string(encoded) + ")"
}

func valueTypeName(value any) string {
	if value == nil {
		return "null"
	}
	if _, ok := objectValue(value); ok {
		return "object"
	}
	if _, ok := arrayValue(value); ok {
		return "array"
	}
	if _, ok := value.(string); ok {
		return "string"
	}
	if _, ok := value.(bool); ok {
		return "boolean"
	}
	if _, ok := numericValue(value); ok {
		return "number"
	}
	return "value"
}

func formatNumber(number float64) string {
	return strconv.FormatFloat(number, 'f', -1, 64)
}
