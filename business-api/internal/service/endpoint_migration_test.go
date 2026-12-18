package service

import (
	"strings"
	"testing"

	"inv-api-server/internal/model"
)

func TestEndpointAppSignatureInterop(t *testing.T) {
	key := EndpointMigrationKey(strings.Repeat("42", 32))
	msg, err := SignEndpointMigration(key, model.EndpointMigration{
		Scope: "app", Revision: 7, APIBaseURL: "https://api-new.example.test/api/v1",
	}, "")
	if err != nil || msg.Signature != "2d0ba2dc3031caf3c906fb777834718a9e6dfa6392e4faade2d5f728b7c80f7435c52f9fc393c2e4ef6b7de0d786130795f6e5372c14889e855157dc2b23f40c" {
		t.Fatalf("cross-language signature mismatch: %+v %v", msg, err)
	}
}

func TestEndpointValidation(t *testing.T) {
	for _, address := range []string{"http://api.my123.fun/api/v1", "https://a@api.my123.fun/api/v1",
		"https://api.my123.fun:65536/api/v1", "https://127.0.0.1/api/v1", "https://api.my123.fun/api/v1?x=1"} {
		if ValidateEndpointMigration(model.EndpointMigrationInput{Scope: "app", APIBaseURL: address, PublishApp: true, AppPercent: 5}) == nil {
			t.Fatalf("accepted %s", address)
		}
	}
	if err := ValidateEndpointMigration(model.EndpointMigrationInput{Scope: "app", APIBaseURL: "https://api.my123.fun/api/v1", PublishApp: true, AppPercent: 5}); err != nil {
		t.Fatal(err)
	}
	input := model.EndpointMigrationInput{Scope: "panel", MQTTHost: "mqtt.my123.fun", MQTTPort: 8883, Targets: []string{"MB00001122334455"}}
	if err := ValidateEndpointMigration(input); err != nil {
		t.Fatal(err)
	}
	input.Targets = append(input.Targets, input.Targets[0])
	if ValidateEndpointMigration(input) == nil {
		t.Fatal("accepted duplicate targets")
	}
}

func TestEndpointAppRollout(t *testing.T) {
	if !EndpointAppEligible(5, "499") || EndpointAppEligible(5, "500") ||
		EndpointAppEligible(5, "-1") || EndpointAppEligible(5, "") ||
		!EndpointAppEligible(100, "") || EndpointAppEligible(0, "0") {
		t.Fatal("unexpected rollout bucket result")
	}
}
