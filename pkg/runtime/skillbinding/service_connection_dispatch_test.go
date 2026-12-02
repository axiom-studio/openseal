package skillbinding_test

import (
	"strings"
	"testing"

	"github.com/axiom-studio/openseal/pkg/models"
	"github.com/axiom-studio/openseal/pkg/runtime/agentrun"
	"github.com/axiom-studio/openseal/pkg/runtime/skillbinding"
	"github.com/axiom-studio/openseal/pkg/runtime/skillbinding/skillbindingtest"
)

func acmeService() map[string]interface{} {
	return map[string]interface{}{"name": "acme-orders", "title": "Acme Orders API", "kind": "api", "signIn": "api-key",
		"fields": []interface{}{map[string]interface{}{"name": "api_key", "label": "API key", "hint": "Settings, API", "secret": true}},
		"notes":  "Header X-Api-Key on https://api.acme.test", "verify": "curl -fsS https://api.acme.test/me"}
}

func TestRequestConnectionSavesAServiceAndShowsItsCard(t *testing.T) {
	ctx, store, _, dispatcher, scope, _ := skillbindingtest.ConnectAppFixture(t)
	run := skillbindingtest.ClaimedSkillActionRun(t, ctx, store, scope, "agent", "worker")
	run.Context = map[string]interface{}{"conversationId": "chat", "triggerMessageId": "message"}
	run.ActingUser = "7"
	agent := models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"}
	request := func(callID string, service map[string]interface{}) (map[string]interface{}, error) {
		return dispatcher.RequestConnection(ctx, agentrun.ActionDispatchInput{Call: &models.ActionCall{ID: callID}, Arguments: map[string]interface{}{"app": map[string]interface{}{"service": service}}}, run, "agent", agent, agent)
	}
	result, err := request("first", acmeService())
	if err != nil {
		t.Fatal(err)
	}
	connections, err := store.ListServiceConnections(ctx, scope, agent)
	if err != nil || len(connections) != 1 {
		t.Fatalf("connections = %v, %v", connections, err)
	}
	connection := connections[0]
	if connection.Name != "acme-orders" || connection.Status != models.ServiceConnectionUnverified || connection.Revision != 1 || connection.Fields[0].Name != "api_key" {
		t.Fatalf("connection = %+v", connection)
	}
	card := result["setupRequest"].(map[string]interface{})
	app := card["app"].(map[string]interface{})
	service := app["service"].(map[string]interface{})
	if service["connectionId"] != connection.ID || service["name"] != "acme-orders" || app["name"] != "Acme Orders API" || app["signIn"] != "api-key" ||
		card["status"] != "pending" || card["mode"] != models.SkillSetupModePerPerson || card["requestedFor"] != "7" {
		t.Fatalf("card = %#v", card)
	}
	stored, err := store.GetSkillSetupRequest(ctx, scope, card["id"].(string))
	if err != nil || skillbinding.ConnectAppKey(*stored.App) != "service:"+connection.ID {
		t.Fatalf("stored card = %+v, %v", stored, err)
	}

	// The same name again, while the card waits: the definition is updated
	// and the waiting card is reused.
	changed := acmeService()
	changed["notes"] = "Bearer token on https://api.acme.test/v2"
	again, err := request("second", changed)
	if err != nil || again["setupRequest"].(map[string]interface{})["id"] != card["id"] {
		t.Fatalf("second request = %#v, %v", again, err)
	}
	updated, err := store.GetServiceConnection(ctx, scope, agent, connection.ID)
	if err != nil || updated.Revision != 2 || updated.Notes != "Bearer token on https://api.acme.test/v2" {
		t.Fatalf("updated = %+v, %v", updated, err)
	}
	if listed, _ := store.ListServiceConnections(ctx, scope, agent); len(listed) != 1 {
		t.Fatalf("same name made a second connection: %v", listed)
	}

	for name, service := range map[string]map[string]interface{}{
		"bad name":  func() map[string]interface{} { s := acmeService(); s["name"] = "Acme"; return s }(),
		"oauth":     func() map[string]interface{} { s := acmeService(); s["signIn"] = "oauth"; return s }(),
		"no fields": func() map[string]interface{} { s := acmeService(); s["fields"] = []interface{}{}; return s }(),
		"extra":     func() map[string]interface{} { s := acmeService(); s["token"] = "x"; return s }(),
	} {
		if _, err := request("refused-"+name, service); !isInteractionRefusal(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestUpdateConnectionChangesTheDefinition(t *testing.T) {
	ctx, store, _, dispatcher, scope, _ := skillbindingtest.ConnectAppFixture(t)
	run := skillbindingtest.ClaimedSkillActionRun(t, ctx, store, scope, "agent", "worker")
	run.Context = map[string]interface{}{"conversationId": "chat", "triggerMessageId": "message"}
	agent := models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"}
	if _, err := dispatcher.RequestConnection(ctx, agentrun.ActionDispatchInput{Call: &models.ActionCall{ID: "create"}, Arguments: map[string]interface{}{"app": map[string]interface{}{"service": acmeService()}}}, run, "agent", agent, agent); err != nil {
		t.Fatal(err)
	}
	connections, _ := store.ListServiceConnections(ctx, scope, agent)
	connection := connections[0]
	connection.Status, connection.Revision = models.ServiceConnectionReady, 2
	if err := store.SaveServiceConnection(ctx, connection, 1); err != nil {
		t.Fatal(err)
	}
	update := func(callID string, arguments map[string]interface{}) (map[string]interface{}, error) {
		return dispatcher.UpdateConnection(ctx, agentrun.ActionDispatchInput{Call: &models.ActionCall{ID: callID}, Arguments: arguments}, run, "agent", agent, agent)
	}
	result, err := update("notes", map[string]interface{}{"connection": "acme-orders", "notes": "Use /v2", "verify": "curl -fsS https://api.acme.test/v2/me"})
	if err != nil || result["setupRequest"] != nil {
		t.Fatalf("notes update = %#v, %v", result, err)
	}
	if summary := result["connection"].(map[string]interface{}); summary["status"] != models.ServiceConnectionUnverified || !strings.Contains(summary["instruction"].(string), "verify_connection") {
		t.Fatalf("summary = %#v", summary)
	}
	current, _ := store.GetServiceConnection(ctx, scope, agent, connection.ID)
	if current.Notes != "Use /v2" || current.Verify != "curl -fsS https://api.acme.test/v2/me" || current.Status != models.ServiceConnectionUnverified || current.Revision != 3 || current.Fields[0].Label != "API key" {
		t.Fatalf("after notes update = %+v", current)
	}

	// Relabelling a field asks for nothing new.
	relabel, err := update("relabel", map[string]interface{}{"connection": "acme-orders", "fields": []interface{}{map[string]interface{}{"name": "api_key", "label": "Secret key", "secret": true}}})
	if err != nil || relabel["setupRequest"] != nil {
		t.Fatalf("relabel = %#v, %v", relabel, err)
	}
	// A new field shows a card for it: the waiting one of this run, which
	// shows the connection's current fields.
	fields := []interface{}{map[string]interface{}{"name": "api_key", "label": "API key", "secret": true}, map[string]interface{}{"name": "account_id", "label": "Account ID", "secret": false}}
	carded, err := update("fields", map[string]interface{}{"connection": "acme-orders", "fields": fields})
	if err != nil || carded["setupRequest"] == nil {
		t.Fatalf("field change = %#v, %v", carded, err)
	}
	if card := carded["setupRequest"].(map[string]interface{}); card["id"] != "connect-app:create" || card["status"] != "pending" || card["mode"] != nil {
		t.Fatalf("card = %#v", card)
	}
	current, _ = store.GetServiceConnection(ctx, scope, agent, connection.ID)
	if len(current.Fields) != 2 {
		t.Fatalf("fields = %+v", current.Fields)
	}

	if _, err := update("missing", map[string]interface{}{"connection": "nope", "notes": "x"}); !isInteractionRefusal(err) {
		t.Fatalf("unknown connection: %v", err)
	}
	if _, err := update("invalid", map[string]interface{}{"connection": "acme-orders", "verify": " "}); !isInteractionRefusal(err) {
		t.Fatalf("blank verify: %v", err)
	}
}

func TestServiceConnectionResolutionInstructionNamesVerify(t *testing.T) {
	r := &models.SkillSetupRequest{SkillName: "Acme Orders API", Status: "resolved",
		App: &models.ConnectAppTarget{Service: &models.ConnectAppService{ConnectionID: models.NewServiceConnectionID(), Name: "acme-orders"}, Name: "Acme Orders API"}}
	r.App.SignIn = models.ServiceSignInAPIKey
	if got := skillbinding.ConnectAppResolutionInstruction(r, nil); !strings.Contains(got, "verify_connection") || !strings.Contains(got, "acme-orders") {
		t.Fatalf("instruction = %q", got)
	}
	r.App.SignIn = models.ServiceSignInWebsiteLogin
	if got := skillbinding.ConnectAppResolutionInstruction(r, nil); strings.Contains(got, "verify_connection") {
		t.Fatalf("website login instruction = %q", got)
	}
}

func TestRequestConnectionFillsTheFixedFieldsOfALiveBrowserKind(t *testing.T) {
	ctx, store, _, dispatcher, scope, _ := skillbindingtest.ConnectAppFixture(t)
	run := skillbindingtest.ClaimedSkillActionRun(t, ctx, store, scope, "agent", "worker")
	run.Context = map[string]interface{}{"conversationId": "chat", "triggerMessageId": "message"}
	run.ActingUser = "7"
	agent := models.ObjectiveOwner{Type: models.OwnerTypeAgent, ID: "agent"}
	request := func(callID string, service map[string]interface{}) (map[string]interface{}, error) {
		return dispatcher.RequestConnection(ctx, agentrun.ActionDispatchInput{Call: &models.ActionCall{ID: callID}, Arguments: map[string]interface{}{"app": map[string]interface{}{"service": service}}}, run, "agent", agent, agent)
	}
	login := func() map[string]interface{} {
		return map[string]interface{}{"name": "shop", "title": "Example Shop", "kind": "other", "signIn": "website-login", "website": "https://shop.example.com"}
	}
	card := func() map[string]interface{} {
		return map[string]interface{}{"name": "card", "title": "Visa", "kind": "other", "signIn": "payment-card"}
	}
	for name, service := range map[string]map[string]interface{}{
		"login with fields": func() map[string]interface{} {
			s := login()
			s["fields"] = []interface{}{map[string]interface{}{"name": "user", "label": "User", "secret": false}}
			return s
		}(),
		"login, no website": func() map[string]interface{} { s := login(); delete(s, "website"); return s }(),
		"login over http":   func() map[string]interface{} { s := login(); s["website"] = "http://shop.example.com"; return s }(),
		"card with verify":  func() map[string]interface{} { s := card(); s["verify"] = "true"; return s }(),
		"card with website": func() map[string]interface{} { s := card(); s["website"] = "https://shop.example.com"; return s }(),
		"api key no verify": func() map[string]interface{} { s := acmeService(); delete(s, "verify"); return s }(),
		"api key no fields": func() map[string]interface{} { s := acmeService(); delete(s, "fields"); return s }(),
	} {
		if _, err := request("refused-"+name, service); !isInteractionRefusal(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, service := range []map[string]interface{}{login(), card()} {
		result, err := request("ok-"+service["name"].(string), service)
		if err != nil || result["setupRequest"] == nil {
			t.Fatalf("%s = %#v, %v", service["signIn"], result, err)
		}
		if signIn := result["setupRequest"].(map[string]interface{})["app"].(map[string]interface{})["signIn"]; signIn != service["signIn"] {
			t.Fatalf("card signIn = %v", signIn)
		}
	}
	connections, err := store.ListServiceConnections(ctx, scope, agent)
	if err != nil || len(connections) != 2 {
		t.Fatalf("connections = %v, %v", connections, err)
	}
	for _, connection := range connections {
		if !models.SameServiceConnectionFields(connection.Fields, models.ServiceSignInFixedFields(connection.SignIn)) || connection.Mountable() {
			t.Fatalf("connection = %+v", connection)
		}
	}

	// update_connection keeps the fixed fields and the status of a kind
	// nothing verifies.
	shop := connections[1]
	if shop.SignIn != models.ServiceSignInWebsiteLogin {
		shop = connections[0]
	}
	shop.Status, shop.Revision = models.ServiceConnectionReady, shop.Revision+1
	if err := store.SaveServiceConnection(ctx, shop, shop.Revision-1); err != nil {
		t.Fatal(err)
	}
	update := func(callID string, arguments map[string]interface{}) (map[string]interface{}, error) {
		return dispatcher.UpdateConnection(ctx, agentrun.ActionDispatchInput{Call: &models.ActionCall{ID: callID}, Arguments: arguments}, run, "agent", agent, agent)
	}
	if _, err := update("fields", map[string]interface{}{"connection": "shop", "fields": []interface{}{map[string]interface{}{"name": "user", "label": "User", "secret": false}}}); !isInteractionRefusal(err) {
		t.Fatalf("fields of a website login changed: %v", err)
	}
	if result, err := update("website", map[string]interface{}{"connection": "shop", "website": "https://www.example.com"}); err != nil || result["connection"] == nil {
		t.Fatalf("website update = %#v, %v", result, err)
	}
	current, _ := store.GetServiceConnection(ctx, scope, agent, shop.ID)
	if current.Website != "https://www.example.com" || current.Status != models.ServiceConnectionReady {
		t.Fatalf("after website update = %+v", current)
	}
}
