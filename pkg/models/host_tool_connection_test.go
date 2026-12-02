package models

import "testing"

func TestHostToolRequestConnections(t *testing.T) {
	connection := HostToolConnection{ID: NewServiceConnectionID(), Name: "acme-orders", Fields: []string{"api_key"}}
	for name, tc := range map[string]struct {
		operation   string
		connections []HostToolConnection
		ok          bool
	}{
		"run_command with one":  {"workspace.run_command", []HostToolConnection{connection}, true},
		"run_command with none": {"workspace.run_command", nil, true},
		"verify with one":       {HostToolOperationVerifyConnection, []HostToolConnection{connection}, true},
		"verify with none":      {HostToolOperationVerifyConnection, nil, false},
		"read_file with one":    {"workspace.read_file", []HostToolConnection{connection}, false},
		"twice":                 {"workspace.run_command", []HostToolConnection{connection, connection}, false},
		"no fields":             {"workspace.run_command", []HostToolConnection{{ID: connection.ID, Name: connection.Name}}, false},
	} {
		err := validateHostToolConnections(HostToolRequest{Operation: tc.operation, Connections: tc.connections})
		if (err == nil) != tc.ok {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}
