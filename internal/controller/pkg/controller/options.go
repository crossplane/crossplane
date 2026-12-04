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

// Package controller contains options specific to pkg controllers.
package controller

import (
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/controller"
	"github.com/crossplane/crossplane-runtime/v2/pkg/version"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xpkg"
)

// Options specific to pkg controllers.
type Options struct {
	controller.Options

	// Client for fetching and parsing packages.
	Client xpkg.Client

	// Namespace used to unpack and run packages.
	Namespace string

	// ServiceAccount is the core Crossplane ServiceAccount name.
	ServiceAccount string

	// PackageRuntime specifies the runtime to use for package runtime.
	PackageRuntime ActiveRuntime

	// MaxConcurrentPackageEstablishers is the maximum number of goroutines to use
	// for establishing Providers, Configurations and Functions.
	MaxConcurrentPackageEstablishers int

	// Versioner reports the running Crossplane version. Packages' Crossplane
	// version constraints are checked against it. Defaults to the version
	// linked into the binary.
	Versioner version.Operations

	// ActivationDeadline is how long activating a LockRevision may wait for
	// a changed package runtime to become ready, from when its handoff
	// starts, or for any other step to make progress, before it gives up.
	ActivationDeadline time.Duration

	// ReadyFor is how long a package runtime must stay healthy before the
	// LockRevision package manager considers it ready.
	ReadyFor time.Duration

	// MaxConcurrentHandoffs is how many package runtimes the LockRevision
	// package manager hands over from old revisions to new ones at once.
	MaxConcurrentHandoffs int
}
