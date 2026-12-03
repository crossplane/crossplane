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

package plan

import (
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
)

// Objects of a kind of package.
type Objects struct {
	// Package is a package of the kind.
	Package v1.Package

	// Revision is a revision of a package of the kind.
	Revision v1.PackageRevision

	// RevisionList is a list of revisions of packages of the kind.
	RevisionList v1.PackageRevisionList
}

// NewObjects returns empty objects of the supplied kind of package.
func NewObjects(kind string) (Objects, error) {
	switch kind {
	case KindProvider:
		return Objects{Package: &v1.Provider{}, Revision: &v1.ProviderRevision{}, RevisionList: &v1.ProviderRevisionList{}}, nil
	case KindConfiguration:
		return Objects{Package: &v1.Configuration{}, Revision: &v1.ConfigurationRevision{}, RevisionList: &v1.ConfigurationRevisionList{}}, nil
	case KindFunction:
		return Objects{Package: &v1.Function{}, Revision: &v1.FunctionRevision{}, RevisionList: &v1.FunctionRevisionList{}}, nil
	}
	return Objects{}, errors.Errorf("unknown kind of package %q", kind)
}

// KindOf returns the kind of a package, or of the package a revision
// installs. It returns an empty string for any other object.
func KindOf(o runtime.Object) string {
	switch o.(type) {
	case *v1.Provider, *v1.ProviderRevision:
		return KindProvider
	case *v1.Configuration, *v1.ConfigurationRevision:
		return KindConfiguration
	case *v1.Function, *v1.FunctionRevision:
		return KindFunction
	}
	return ""
}
