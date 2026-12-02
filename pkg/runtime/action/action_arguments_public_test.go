package action

import "testing"

// A boolean cannot carry credential material, so a flag named like one (a
// service connection field's "secret") is kept; a string of that name is
// still stripped before persistence and redacted on approvals.
func TestSensitiveNamedBooleansArePersisted(t *testing.T) {
	field := map[string]interface{}{"type": "object", "properties": map[string]interface{}{
		"name": map[string]interface{}{"type": "string"}, "secret": map[string]interface{}{"type": "boolean"},
	}}
	schema := map[string]interface{}{"type": "object", "properties": map[string]interface{}{
		"fields": map[string]interface{}{"type": "array", "items": field},
		"token":  map[string]interface{}{"type": "string"},
	}}
	arguments := map[string]interface{}{"fields": []interface{}{map[string]interface{}{"name": "api_key", "secret": true}}, "token": "raw"}
	persisted := persistedActionArguments(arguments, schema)
	first := persisted["fields"].([]interface{})[0].(map[string]interface{})
	if first["secret"] != true || first["name"] != "api_key" {
		t.Fatalf("persisted field = %#v", first)
	}
	if _, kept := persisted["token"]; kept {
		t.Fatalf("a sensitive string was persisted: %#v", persisted)
	}
	approval := sanitizeApprovalValue(arguments, schema).(map[string]interface{})
	if approval["fields"].([]interface{})[0].(map[string]interface{})["secret"] != true || approval["token"] != "[REDACTED]" {
		t.Fatalf("approval arguments = %#v", approval)
	}
}

// Under an anyOf of object shapes (request_connection's app), the branch
// whose properties cover the value describes it.
func TestSensitiveNamedBooleansUnderAnyOf(t *testing.T) {
	field := map[string]interface{}{"type": "object", "properties": map[string]interface{}{
		"name": map[string]interface{}{"type": "string"}, "secret": map[string]interface{}{"type": "boolean"},
	}}
	service := map[string]interface{}{"type": "object", "properties": map[string]interface{}{
		"fields": map[string]interface{}{"type": "array", "items": field}}}
	schema := map[string]interface{}{"type": "object", "properties": map[string]interface{}{
		"app": map[string]interface{}{"anyOf": []interface{}{
			map[string]interface{}{"type": "string"},
			map[string]interface{}{"type": "object", "properties": map[string]interface{}{"address": map[string]interface{}{"type": "string"}}},
			map[string]interface{}{"type": "object", "properties": map[string]interface{}{"service": service}},
		}},
	}}
	arguments := map[string]interface{}{"app": map[string]interface{}{"service": map[string]interface{}{
		"fields": []interface{}{map[string]interface{}{"name": "token", "secret": true}}}}}
	persisted := persistedActionArguments(arguments, schema)
	first := persisted["app"].(map[string]interface{})["service"].(map[string]interface{})["fields"].([]interface{})[0].(map[string]interface{})
	if first["secret"] != true {
		t.Fatalf("persisted field = %#v", first)
	}
}
