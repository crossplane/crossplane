/*
Copyright 2026 The Crossplane Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package rbac

import (
	"testing"

	"github.com/alecthomas/kong"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
)

func TestParse(t *testing.T) {
	cases := map[string]struct {
		reason string
		args   []string
		want   error
	}{
		"ProviderClusterRole": {
			reason: "The RBAC manager should accept the --provider-clusterrole flag earlier Helm charts pass.",
			args:   []string{"start", "--namespace=crossplane-system", "--provider-clusterrole=crossplane:allowed-provider-permissions"},
			want:   nil,
		},
		"UnknownFlag": {
			reason: "The RBAC manager should reject a flag it doesn't know.",
			args:   []string{"start", "--not-a-flag"},
			want:   cmpopts.AnyError,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			k, err := kong.New(&Command{})
			if err != nil {
				t.Fatalf("kong.New(...): %v", err)
			}

			_, err = k.Parse(tc.args)
			if diff := cmp.Diff(tc.want, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nParse(...): -want error, +got error:\n%s", tc.reason, diff)
			}
		})
	}
}
