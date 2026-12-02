package models

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// A service connection is how an Agent or Team reaches a service no catalog
// app covers: an HTTP API, a database or anything else a command in the
// chat's VM can talk to. The record is the definition the agent wrote (the
// fields a person fills in, notes on how to use it, a command that checks
// it); the values themselves are a person's app account on the host, of app
// ServiceConnectionAppKey(ID), and are only ever written into the VM as files
// under /run/secrets/<name>/<field> for one command.

// ServiceConnectionIDPrefix starts every ServiceConnection.ID, followed by 24
// lowercase hex digits.
const ServiceConnectionIDPrefix = "service-connection-"

// ServiceConnectionAppKey is the App of the app account that holds a
// connection's values: "service:" and the connection's ID.
func ServiceConnectionAppKey(id string) string { return "service:" + id }

// NewServiceConnectionID returns a fresh connection ID.
func NewServiceConnectionID() string {
	var random [12]byte
	if _, err := rand.Read(random[:]); err != nil {
		panic("service connection id: " + err.Error())
	}
	return ServiceConnectionIDPrefix + hex.EncodeToString(random[:])
}

// Connection kinds: what the service is.
const (
	ServiceKindAPI      = "api"
	ServiceKindDatabase = "database"
	ServiceKindOther    = "other"
)

// How a person signs in to a service connection. OAuth comes later.
const (
	ServiceSignInAPIKey   = AppSignInAPIKey
	ServiceSignInSecrets  = "secrets"
	ServiceSignInDatabase = "database"
)

// Connection statuses. Only verify_connection sets ready or failing; every
// change to the definition or the saved values makes it unverified again.
const (
	ServiceConnectionUnverified = "unverified"
	ServiceConnectionReady      = "ready"
	ServiceConnectionFailing    = "failing"
)

// Limits of a connection definition.
const (
	MaximumServiceConnectionFields   = 12
	MaximumServiceConnectionTitle    = 120
	MaximumServiceConnectionLabel    = 120
	MaximumServiceConnectionHint     = 500
	MaximumServiceConnectionNotes    = 4096
	MaximumServiceConnectionVerify   = 2048
	MaximumServiceConnectionCheckOut = 2048
)

var (
	ErrServiceConnectionNotFound = errors.New("service connection not found")
	ErrServiceConnectionConflict = errors.New("service connection revision conflict")
	ErrInvalidServiceConnection  = errors.New("invalid service connection")
)

var (
	serviceConnectionNamePattern  = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)
	serviceConnectionFieldPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
	serviceConnectionIDPattern    = regexp.MustCompile(`^` + ServiceConnectionIDPrefix + `[0-9a-f]{24}$`)
)

// IsValidServiceConnectionName reports a connection name: the agent's handle
// and the directory under /run/secrets.
func IsValidServiceConnectionName(name string) bool {
	return serviceConnectionNamePattern.MatchString(name)
}

// IsValidServiceConnectionID reports a ServiceConnection.ID.
func IsValidServiceConnectionID(id string) bool { return serviceConnectionIDPattern.MatchString(id) }

// ServiceConnectionField is one value a person enters for a connection. Its
// name is also the file name under /run/secrets/<connection>/.
type ServiceConnectionField struct {
	Name   string `json:"name"`
	Label  string `json:"label"`
	Hint   string `json:"hint,omitempty"` // where to find it, in the agent's words
	Secret bool   `json:"secret"`
}

// ServiceConnectionCheck is the outcome of the last verify_connection.
type ServiceConnectionCheck struct {
	At       time.Time `json:"at"`
	RunID    string    `json:"runId"`
	ExitCode int       `json:"exitCode"`
	Output   string    `json:"output"` // masked by the host, at most 2 KB
}

// ServiceConnection is an Agent's or Team's definition of a service it uses.
type ServiceConnection struct {
	Scope     Scope                    `json:"scope"`
	Owner     ObjectiveOwner           `json:"owner"`
	ID        string                   `json:"id"`
	Name      string                   `json:"name"`
	Title     string                   `json:"title"`
	Kind      string                   `json:"kind"`
	SignIn    string                   `json:"signIn"`
	Fields    []ServiceConnectionField `json:"fields"`
	Notes     string                   `json:"notes"`
	Verify    string                   `json:"verify"`
	Status    string                   `json:"status"`
	LastCheck *ServiceConnectionCheck  `json:"lastCheck,omitempty"`
	Revision  int64                    `json:"revision"`
	CreatedAt time.Time                `json:"createdAt"`
	UpdatedAt time.Time                `json:"updatedAt"`
}

// ServiceConnectionValidationError names the invalid field and why.
type ServiceConnectionValidationError struct {
	Field   string
	Problem string
}

func (e *ServiceConnectionValidationError) Error() string {
	return "invalid service connection: " + e.Field + " " + e.Problem
}
func (e *ServiceConnectionValidationError) Unwrap() error { return ErrInvalidServiceConnection }

func invalidServiceConnection(field, problem string) error {
	return &ServiceConnectionValidationError{Field: field, Problem: problem}
}

// ValidateDefinition checks what the agent writes: title, kind, sign-in,
// fields, notes and verify command.
func (c *ServiceConnection) ValidateDefinition() error {
	if c == nil {
		return invalidServiceConnection("connection", "is required")
	}
	if !IsValidServiceConnectionName(c.Name) {
		return invalidServiceConnection("name", "must be lowercase letters, digits and dashes, start with a letter and be at most 40 characters")
	}
	if strings.TrimSpace(c.Title) == "" || c.Title != strings.TrimSpace(c.Title) || utf8.RuneCountInString(c.Title) > MaximumServiceConnectionTitle {
		return invalidServiceConnection("title", "must contain between 1 and 120 characters")
	}
	switch c.Kind {
	case ServiceKindAPI, ServiceKindDatabase, ServiceKindOther:
	default:
		return invalidServiceConnection("kind", "must be api, database or other")
	}
	switch c.SignIn {
	case ServiceSignInAPIKey, ServiceSignInSecrets, ServiceSignInDatabase:
	default:
		return invalidServiceConnection("signIn", "must be api-key, secrets or database")
	}
	if err := validateServiceConnectionFields(c.Fields); err != nil {
		return err
	}
	if len(c.Notes) > MaximumServiceConnectionNotes || !utf8.ValidString(c.Notes) {
		return invalidServiceConnection("notes", "must be at most 4096 bytes of text")
	}
	if strings.TrimSpace(c.Verify) == "" || len(c.Verify) > MaximumServiceConnectionVerify || !utf8.ValidString(c.Verify) {
		return invalidServiceConnection("verify", "must be a command of 1 to 2048 bytes")
	}
	return nil
}

func validateServiceConnectionFields(fields []ServiceConnectionField) error {
	if len(fields) == 0 || len(fields) > MaximumServiceConnectionFields {
		return invalidServiceConnection("fields", "must list between 1 and 12 fields")
	}
	seen := make(map[string]bool, len(fields))
	for _, field := range fields {
		if !serviceConnectionFieldPattern.MatchString(field.Name) || seen[field.Name] {
			return invalidServiceConnection("fields", "need unique names of lowercase letters, digits and underscores, starting with a letter, at most 40 characters")
		}
		seen[field.Name] = true
		if strings.TrimSpace(field.Label) == "" || utf8.RuneCountInString(field.Label) > MaximumServiceConnectionLabel {
			return invalidServiceConnection("fields", "need a label of 1 to 120 characters")
		}
		if utf8.RuneCountInString(field.Hint) > MaximumServiceConnectionHint {
			return invalidServiceConnection("fields", "have a hint of at most 500 characters")
		}
	}
	return nil
}

// Validate checks the whole stored record.
func (c *ServiceConnection) Validate() error {
	if err := c.ValidateDefinition(); err != nil {
		return err
	}
	if c.Scope.Validate() != nil {
		return invalidServiceConnection("scope", "must identify a workspace")
	}
	if c.Owner.Validate() != nil {
		return invalidServiceConnection("owner", "must be an Agent or Team")
	}
	if !IsValidServiceConnectionID(c.ID) {
		return invalidServiceConnection("id", "must be "+ServiceConnectionIDPrefix+" and 24 hex digits")
	}
	switch c.Status {
	case ServiceConnectionUnverified, ServiceConnectionReady, ServiceConnectionFailing:
	default:
		return invalidServiceConnection("status", "must be unverified, ready or failing")
	}
	if check := c.LastCheck; check != nil {
		if check.At.IsZero() || !IsValidOpaqueIdentifier(check.RunID, 256) || len(check.Output) > MaximumServiceConnectionCheckOut {
			return invalidServiceConnection("lastCheck", "needs a time, a run and at most 2048 bytes of output")
		}
	}
	if c.Revision < 1 {
		return invalidServiceConnection("revision", "must be positive")
	}
	if c.CreatedAt.IsZero() || c.UpdatedAt.Before(c.CreatedAt) {
		return invalidServiceConnection("timestamps", "must describe a valid lifecycle")
	}
	return nil
}

// FieldNames are the connection's field names in definition order.
func (c *ServiceConnection) FieldNames() []string {
	names := make([]string, 0, len(c.Fields))
	for _, field := range c.Fields {
		names = append(names, field.Name)
	}
	return names
}

// SameServiceConnectionFields reports whether two definitions ask the person for the same
// values: the same field names, in any order.
func SameServiceConnectionFields(left, right []ServiceConnectionField) bool {
	if len(left) != len(right) {
		return false
	}
	names := make(map[string]bool, len(left))
	for _, field := range left {
		names[field.Name] = true
	}
	for _, field := range right {
		if !names[field.Name] {
			return false
		}
	}
	return true
}

// CloneServiceConnection copies c, its fields and its last check.
func CloneServiceConnection(c *ServiceConnection) *ServiceConnection {
	if c == nil {
		return nil
	}
	clone := *c
	clone.Fields = append([]ServiceConnectionField(nil), c.Fields...)
	if c.LastCheck != nil {
		check := *c.LastCheck
		clone.LastCheck = &check
	}
	return &clone
}

// ServiceConnectionStore keeps the connection definitions of Agents and
// Teams. A name is unique per owner.
type ServiceConnectionStore interface {
	// GetServiceConnection returns ErrServiceConnectionNotFound when owner
	// has no connection with the ID.
	GetServiceConnection(ctx context.Context, scope Scope, owner ObjectiveOwner, id string) (*ServiceConnection, error)
	// FindServiceConnection returns the connection with the ID in scope,
	// whoever owns it, or ErrServiceConnectionNotFound. A host reads an app
	// account's connection with it: the account names only the ID.
	FindServiceConnection(ctx context.Context, scope Scope, id string) (*ServiceConnection, error)
	// ListServiceConnections lists owner's connections by name.
	ListServiceConnections(ctx context.Context, scope Scope, owner ObjectiveOwner) ([]*ServiceConnection, error)
	// SaveServiceConnection creates c (expected 0) or replaces the revision
	// expected; c.Revision must be expected+1. A lost race or a taken name
	// is ErrServiceConnectionConflict.
	SaveServiceConnection(ctx context.Context, c *ServiceConnection, expected int64) error
}
