/*
Copyright 2021 The Crossplane Authors.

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

// Package controller contains options specific to rbac controllers.
package controller

import (
	"github.com/crossplane/crossplane-runtime/v2/pkg/controller"
)

// Options specific to rbac controllers.
type Options struct {
	controller.Options

	// Namespace in which core Crossplane creates package runtimes. It must match
	// core Crossplane's --namespace.
	Namespace string

	// LockRevisions grants each provider access to the APIs of the
	// providers it depends on, as LockRevisions record them, rather than to
	// the APIs of its provider family. Core Crossplane must run the
	// LockRevision package manager.
	LockRevisions bool
}
