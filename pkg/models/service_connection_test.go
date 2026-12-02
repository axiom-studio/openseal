package models

import (
	"strings"
	"testing"
	"time"
)

func testServiceConnection() *ServiceConnection {
	now := time.Now().UTC()
	return &ServiceConnection{Scope: Scope{Kind: "tenant", ID: "a"}, Owner: ObjectiveOwner{Type: OwnerTypeAgent, ID: "agent"},
		ID: NewServiceConnectionID(), Name: "acme-orders", Title: "Acme Orders API", Kind: ServiceKindAPI, SignIn: ServiceSignInAPIKey,
		Fields: []ServiceConnectionField{{Name: "api_key", Label: "API key", Hint: "Settings, API", Secret: true}},
		Notes:  "Send the key as the X-Api-Key header to https://api.acme.test.", Verify: `curl -fsS -H "X-Api-Key: $(cat /run/secrets/acme-orders/api_key)" https://api.acme.test/me`,
		Status: ServiceConnectionUnverified, Revision: 1, CreatedAt: now, UpdatedAt: now}
}

func TestServiceConnectionValidation(t *testing.T) {
	if err := testServiceConnection().Validate(); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(testServiceConnection().ID, ServiceConnectionIDPrefix) || len(testServiceConnection().ID) != len(ServiceConnectionIDPrefix)+24 {
		t.Fatal("connection id has the wrong shape")
	}
	if ServiceConnectionAppKey("service-connection-x") != "service:service-connection-x" {
		t.Fatal("app key")
	}
	fields := func(n int) []ServiceConnectionField {
		list := make([]ServiceConnectionField, n)
		for i := range list {
			list[i] = ServiceConnectionField{Name: "f" + string(rune('a'+i)), Label: "F"}
		}
		return list
	}
	for name, change := range map[string]func(*ServiceConnection){
		"uppercase name":  func(c *ServiceConnection) { c.Name = "Acme" },
		"leading digit":   func(c *ServiceConnection) { c.Name = "1acme" },
		"long name":       func(c *ServiceConnection) { c.Name = "a" + strings.Repeat("b", 40) },
		"empty title":     func(c *ServiceConnection) { c.Title = " " },
		"unknown kind":    func(c *ServiceConnection) { c.Kind = "queue" },
		"oauth":           func(c *ServiceConnection) { c.SignIn = AppSignInOAuth },
		"no fields":       func(c *ServiceConnection) { c.Fields = nil },
		"13 fields":       func(c *ServiceConnection) { c.Fields = fields(13) },
		"dash in field":   func(c *ServiceConnection) { c.Fields[0].Name = "api-key" },
		"duplicate field": func(c *ServiceConnection) { c.Fields = append(c.Fields, c.Fields[0]) },
		"no label":        func(c *ServiceConnection) { c.Fields[0].Label = "" },
		"long hint":       func(c *ServiceConnection) { c.Fields[0].Hint = strings.Repeat("h", 501) },
		"long notes":      func(c *ServiceConnection) { c.Notes = strings.Repeat("n", 4097) },
		"no verify":       func(c *ServiceConnection) { c.Verify = " " },
		"long verify":     func(c *ServiceConnection) { c.Verify = strings.Repeat("v", 2049) },
		"unknown status":  func(c *ServiceConnection) { c.Status = "ok" },
		"bad id":          func(c *ServiceConnection) { c.ID = "service-connection-xyz" },
		"no owner":        func(c *ServiceConnection) { c.Owner = ObjectiveOwner{} },
		"long check output": func(c *ServiceConnection) {
			c.LastCheck = &ServiceConnectionCheck{At: c.CreatedAt, RunID: "run", Output: strings.Repeat("o", 2049)}
		},
		"zero revision": func(c *ServiceConnection) { c.Revision = 0 },
	} {
		c := testServiceConnection()
		change(c)
		if err := c.Validate(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	c := testServiceConnection()
	c.Fields = fields(12)
	if err := c.Validate(); err != nil {
		t.Fatalf("12 fields refused: %v", err)
	}
}

func TestServiceConnectionSameFields(t *testing.T) {
	a := []ServiceConnectionField{{Name: "host", Label: "Host"}, {Name: "password", Label: "Password", Secret: true}}
	b := []ServiceConnectionField{{Name: "password", Label: "Pass"}, {Name: "host", Label: "Server"}}
	if !SameServiceConnectionFields(a, b) {
		t.Fatal("relabelled fields count as changed")
	}
	if SameServiceConnectionFields(a, b[:1]) || SameServiceConnectionFields(a, []ServiceConnectionField{{Name: "host"}, {Name: "user"}}) {
		t.Fatal("changed fields count as the same")
	}
}

func TestServiceConnectionFixedSignIns(t *testing.T) {
	login := testServiceConnection()
	login.SignIn, login.Website, login.Verify, login.Fields = ServiceSignInWebsiteLogin, "https://shop.example.com", "", ServiceSignInFixedFields(ServiceSignInWebsiteLogin)
	card := testServiceConnection()
	card.SignIn, card.Verify, card.Fields = ServiceSignInPaymentCard, "", ServiceSignInFixedFields(ServiceSignInPaymentCard)
	for name, c := range map[string]*ServiceConnection{"website login": login, "payment card": card} {
		if err := c.Validate(); err != nil {
			t.Fatalf("%s refused: %v", name, err)
		}
		if c.Mountable() || c.Verifiable() {
			t.Fatalf("%s is mountable in the VM", name)
		}
	}
	if !testServiceConnection().Mountable() || !testServiceConnection().Verifiable() {
		t.Fatal("an api-key connection is not mountable")
	}
	withVerify := *login
	withVerify.Verify = "true"
	if err := withVerify.Validate(); err != nil {
		t.Fatalf("a website login with a verify command refused: %v", err)
	}
	optional := 0
	for _, field := range card.Fields {
		if field.Optional {
			optional++
		}
	}
	if optional == 0 || len(card.Fields) == optional {
		t.Fatal("payment card fields need required and optional ones")
	}
	for name, change := range map[string]func(){
		"login without website":      func() { login.Website = "" },
		"login over http":            func() { login.Website = "http://shop.example.com" },
		"login website with path":    func() { login.Website = "https://shop.example.com/login" },
		"login website with user":    func() { login.Website = "https://me@shop.example.com" },
		"login with agent fields":    func() { login.Fields = []ServiceConnectionField{{Name: "username", Label: "User"}} },
		"login with a field dropped": func() { login.Fields = login.Fields[:2] },
		"card with website":          func() { card.Website = "https://shop.example.com" },
		"card with verify":           func() { card.Verify = "true" },
		"api key with website": func() {
			card.SignIn, card.Fields, card.Verify, card.Website = ServiceSignInAPIKey, []ServiceConnectionField{{Name: "k", Label: "K"}}, "true", "https://a.example"
		},
	} {
		savedLogin, savedCard := *login, *card
		change()
		if login.Validate() == nil && card.Validate() == nil {
			t.Errorf("%s accepted", name)
		}
		*login, *card = savedLogin, savedCard
	}
}
