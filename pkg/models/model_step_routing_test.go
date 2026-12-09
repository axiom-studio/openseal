package models

import (
	"errors"
	"testing"
)

func TestModelStepRoutingValidate(t *testing.T) {
	for _, tc := range []struct {
		routing *ModelStepRouting
		valid   bool
	}{
		{nil, true},
		{&ModelStepRouting{Priority: "speed"}, true},
		{&ModelStepRouting{Priority: ""}, false},
		{&ModelStepRouting{Priority: "Speed"}, false},
		{&ModelStepRouting{Priority: "speed first"}, false},
		{&ModelStepRouting{Priority: "speed", Step: &ModelStepRoutingStep{Kind: "tools", Difficulty: "easy", AnswerTokens: 80}}, true},
		{&ModelStepRouting{Priority: "speed", Step: &ModelStepRoutingStep{Kind: "tools", Difficulty: "easy"}}, true},
		{&ModelStepRouting{Priority: "speed", Step: &ModelStepRoutingStep{Kind: "", Difficulty: "easy"}}, false},
		{&ModelStepRouting{Priority: "speed", Step: &ModelStepRoutingStep{Kind: "tools", Difficulty: "Easy"}}, false},
		{&ModelStepRouting{Priority: "speed", Step: &ModelStepRoutingStep{Kind: "tools", Difficulty: "easy", AnswerTokens: -1}}, false},
		{&ModelStepRouting{Priority: "speed", Step: &ModelStepRoutingStep{Kind: "tools", Difficulty: "easy", AnswerTokens: MaximumRoutingAnswerTokens + 1}}, false},
		{&ModelStepRouting{Priority: "speed", Step: &ModelStepRoutingStep{Kind: "tools", Difficulty: "easy", Effort: "none"}}, true},
		{&ModelStepRouting{Priority: "speed", Step: &ModelStepRoutingStep{Kind: "tools", Difficulty: "easy", Effort: "None"}}, false},
		{&ModelStepRouting{Priority: "speed", Step: &ModelStepRoutingStep{Kind: "tools", Difficulty: "easy", ServiceTier: "priority"}}, true},
		{&ModelStepRouting{Priority: "speed", Step: &ModelStepRoutingStep{Kind: "tools", Difficulty: "easy", ServiceTier: "Priority"}}, false},
	} {
		err := tc.routing.validate()
		if (err == nil) != tc.valid || err != nil && !errors.Is(err, ErrInvalidModelStepRequest) {
			t.Errorf("%#v: validate = %v, want valid %t", tc.routing, err, tc.valid)
		}
	}
}
