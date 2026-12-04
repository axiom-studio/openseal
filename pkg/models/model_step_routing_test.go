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
	} {
		err := tc.routing.validate()
		if (err == nil) != tc.valid || err != nil && !errors.Is(err, ErrInvalidModelStepRequest) {
			t.Errorf("%#v: validate = %v, want valid %t", tc.routing, err, tc.valid)
		}
	}
}
