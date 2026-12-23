# CI check builders for Crossplane.
#
# Checks run inside the Nix sandbox without network or filesystem access. This
# makes them fully reproducible but means Go modules must come from the module
# cache pinned by nix/vendor-hashes.nix.
#
# Most checks use buildGoModule with proxyVendor, which makes the full module
# graph available offline (so the sandboxed checkPhase can `go test`/`go
# generate`). This is different from apps, which run outside the sandbox and
# can access Go modules normally.
#
# All checks are builder functions that take an attrset of arguments and return
# a derivation. The actual check definitions live in flake.nix.
{ pkgs, self }:
let
  # Go builders backed by a single shared per-module vendor cache.
  # See nix/go-builders.nix.
  inherit (import ./go-builders.nix { inherit pkgs self; }) buildRoot buildApis;
in
{
  # Run Go unit tests with coverage
  test =
    { version }:
    buildRoot {
      pname = "crossplane-test";
      inherit version;
      src = self;

      env.CGO_ENABLED = "0";

      dontBuild = true;

      checkPhase = ''
        runHook preCheck
        go test -covermode=count -coverprofile=coverage.txt ./cmd/... ./internal/...
        runHook postCheck
      '';

      installPhase = ''
        mkdir -p $out
        cp coverage.txt $out/
      '';
    };

  # Run Go unit tests with coverage for the apis module.
  testAPIs =
    { version }:
    buildApis {
      pname = "crossplane-apis-test";
      inherit version;
      src = "${self}/apis";

      env.CGO_ENABLED = "0";

      dontBuild = true;

      checkPhase = ''
        runHook preCheck
        go test -covermode=count -coverprofile=coverage.txt ./...
        runHook postCheck
      '';

      installPhase = ''
        mkdir -p $out
        cp coverage.txt $out/
      '';
    };

  # Run golangci-lint (without --fix, since source is read-only)
  goLint =
    { version }:
    buildRoot {
      pname = "crossplane-go-lint";
      inherit version;
      src = self;

      env.CGO_ENABLED = "0";

      nativeBuildInputs = [ pkgs.golangci-lint ];

      dontBuild = true;

      checkPhase = ''
        runHook preCheck
        export GOLANGCI_LINT_CACHE=$TMPDIR/.cache/golangci-lint
        golangci-lint run
        runHook postCheck
      '';

      installPhase = ''
        mkdir -p $out
        touch $out/.lint-passed
      '';
    };

  # Run golangci-lint (without --fix, since source is read-only) for the apis module.
  goLintAPIs =
    { version }:
    buildApis {
      pname = "crossplane-apis-go-lint";
      inherit version;
      src = "${self}/apis";

      env.CGO_ENABLED = "0";

      nativeBuildInputs = [ pkgs.golangci-lint ];

      dontBuild = true;

      checkPhase = ''
        runHook preCheck
        export GOLANGCI_LINT_CACHE=$TMPDIR/.cache/golangci-lint
        golangci-lint run --config=${self}/.golangci.yml
        runHook postCheck
      '';

      installPhase = ''
        mkdir -p $out
        touch $out/.lint-passed
      '';
    };

  # Run Helm linter
  helmLint =
    _:
    pkgs.runCommand "crossplane-helm-lint"
      {
        nativeBuildInputs = [ pkgs.kubernetes-helm ];
      }
      ''
        chart=${self}/cluster/charts/crossplane
        helm lint "$chart"

        helm template crossplane "$chart" > "$TMPDIR/default.yaml"
        test "$(grep -c 'runAsNonRoot: true' "$TMPDIR/default.yaml")" -eq 4
        test "$(grep -c 'allowPrivilegeEscalation: false' "$TMPDIR/default.yaml")" -eq 4
        test "$(grep -c 'readOnlyRootFilesystem: true' "$TMPDIR/default.yaml")" -eq 4
        test "$(grep -c -- '- ALL' "$TMPDIR/default.yaml")" -eq 4
        test "$(grep -c 'type: RuntimeDefault' "$TMPDIR/default.yaml")" -eq 4
        if grep -q '^kind: NetworkPolicy$' "$TMPDIR/default.yaml"; then
          echo "NetworkPolicy must be disabled by default"
          exit 1
        fi

        cat > "$TMPDIR/security-values.yaml" <<EOF
        webhooks:
          port: 8080
        metrics:
          enabled: true
          port: 9100
        networkPolicy:
          enabled: true
          metricsIngressFrom:
            - namespaceSelector:
                matchLabels:
                  kubernetes.io/metadata.name: monitoring
        EOF

        helm template crossplane "$chart" \
          --values "$TMPDIR/security-values.yaml" > "$TMPDIR/security.yaml"
        helm template crossplane "$chart" \
          --values "$TMPDIR/security-values.yaml" \
          --show-only templates/networkpolicy.yaml > "$TMPDIR/networkpolicy.yaml"
        grep -q '^kind: NetworkPolicy$' "$TMPDIR/security.yaml"
        grep -q 'kubernetes.io/metadata.name: monitoring' "$TMPDIR/security.yaml"
        grep -q 'value: "8080"' "$TMPDIR/security.yaml"
        grep -q 'containerPort: 8080' "$TMPDIR/security.yaml"
        grep -q 'containerPort: 9100' "$TMPDIR/security.yaml"
        grep -q 'targetPort: 8080' "$TMPDIR/security.yaml"
        grep -q 'port: webhooks' "$TMPDIR/networkpolicy.yaml"
        grep -q 'port: metrics' "$TMPDIR/networkpolicy.yaml"
        if grep -Eq '^[[:space:]]+port: [0-9]+$' "$TMPDIR/networkpolicy.yaml"; then
          echo "NetworkPolicy must use named container ports"
          exit 1
        fi

        mkdir -p $out
        touch $out/.lint-passed
      '';

  # Verify generated code matches committed code
  generate =
    { version }:
    buildRoot {
      pname = "crossplane-generate-check";
      inherit version;
      src = self;

      env.CGO_ENABLED = "0";

      nativeBuildInputs = [
        pkgs.kubectl
        pkgs.helm-docs
        pkgs.buf
        pkgs.unstable.goverter
        pkgs.protoc-gen-go
        pkgs.protoc-gen-go-grpc
        pkgs.kubernetes-controller-tools
      ];

      dontBuild = true;

      checkPhase = ''
        runHook preCheck

        echo "Running go generate..."
        go generate -tags generate .

        echo "Generating Helm chart docs..."
        helm-docs --chart-search-root=cluster/charts

        echo "Comparing against committed source..."
        if ! diff -rq apis ${self}/apis > /dev/null 2>&1 || \
           ! diff -rq internal ${self}/internal > /dev/null 2>&1 || \
           ! diff -rq proto ${self}/proto > /dev/null 2>&1 || \
           ! diff -rq cluster/crds ${self}/cluster/crds > /dev/null 2>&1 || \
           ! diff -rq cluster/webhookconfigurations ${self}/cluster/webhookconfigurations > /dev/null 2>&1 || \
           ! diff -rq cluster/charts ${self}/cluster/charts > /dev/null 2>&1; then
          echo "ERROR: Generated code is out of date. Run 'nix run .#generate' and commit."
          exit 1
        fi

        runHook postCheck
      '';

      installPhase = ''
        mkdir -p $out
        touch $out/.generate-passed
      '';
    };

  # Verify generated code matches committed code for the apis module.
  generateAPIs =
    { version }:
    buildApis {
      pname = "crossplane-apis-generate-check";
      inherit version;
      src = "${self}/apis";

      env.CGO_ENABLED = "0";

      nativeBuildInputs = [
        pkgs.kubectl
        pkgs.helm-docs
        pkgs.unstable.goverter
        pkgs.kubernetes-controller-tools
      ];

      dontBuild = true;

      checkPhase = ''
        runHook preCheck

        # cluster/webhookconfigurations contains some non-generated files. Copy
        # the existing version into our build context so we can detect changes
        # from generate, considering the manually populated bits.
        mkdir ../cluster
        cp -R ${self}/cluster/webhookconfigurations ../cluster/

        echo "Running go generate..."
        go generate -tags generate .

        echo "Patching CRDs..."
        kubectl patch --local --type=json \
          --patch-file ${self}/cluster/crd-patches/pkg.crossplane.io_deploymentruntimeconfigs.yaml \
          --filename ../cluster/crds/pkg.crossplane.io_deploymentruntimeconfigs.yaml \
          --output=yaml > /tmp/patched.yaml \
          && mv /tmp/patched.yaml ../cluster/crds/pkg.crossplane.io_deploymentruntimeconfigs.yaml

        echo "Comparing against committed source..."
        if ! diff -rq --exclude vendor . ${self}/apis > /dev/null 2>&1 || \
           ! diff -rq ../cluster/crds ${self}/cluster/crds > /dev/null 2>&1 || \
           ! diff -rq ../cluster/webhookconfigurations ${self}/cluster/webhookconfigurations > /dev/null 2>&1; then
          echo "ERROR: Generated code is out of date. Run 'nix run .#generate' and commit."
          exit 1
        fi

        runHook postCheck
      '';

      installPhase = ''
        mkdir -p $out
        touch $out/.generate-passed
      '';
    };

  # Run shell linters (shellcheck, shfmt)
  shellLint =
    _:
    pkgs.runCommand "crossplane-shell-lint"
      {
        nativeBuildInputs = [
          pkgs.findutils
          pkgs.shellcheck
          pkgs.shfmt
        ];
      }
      ''
        cd ${self}
        find . -name '*.sh' -type f | while read -r script; do
          shellcheck "$script"
          shfmt -d "$script"
        done
        mkdir -p $out
        touch $out/.shell-lint-passed
      '';

  # Run Nix linters (statix, deadnix, nixfmt)
  nixLint =
    _:
    pkgs.runCommand "crossplane-nix-lint"
      {
        nativeBuildInputs = [
          pkgs.statix
          pkgs.deadnix
          pkgs.nixfmt
        ];
      }
      ''
        statix check ${self}
        deadnix --fail ${self}/flake.nix ${self}/nix
        nixfmt --check ${self}/flake.nix ${self}/nix/*.nix
        mkdir -p $out
        touch $out/.nix-lint-passed
      '';
}
