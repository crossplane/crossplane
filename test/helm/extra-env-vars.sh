#!/usr/bin/env bash

set -euo pipefail

CHART="${1:-./cluster/charts/crossplane}"
TMP_DIR="$(mktemp -d)"

trap 'rm -rf "$TMP_DIR"' EXIT

render() {
    helm template crossplane "$CHART" \
        --namespace crossplane-system \
        --set rbacManager.deploy=true "$@"
}

assert() {
    yq -e "$1" "$2" > /dev/null
}

expect_failure() {
    local expected="$1"
    shift
    local output

    if output=$(render "$@" 2>&1); then
        echo "ERROR: Expected rendering to fail"
        exit 1
    fi

    if [[ "$output" != *"$expected"* ]]; then
        echo "ERROR: Unexpected failure"
        echo "$output"
        exit 1
    fi
}

cat > "$TMP_DIR/values.yaml" <<'EOF'
extraEnvVarsCrossplane: &testEnv
  HTTP_PROXY:
    valueFrom:
      secretKeyRef:
        name: proxy-secret
        key: proxy-url
  APP_REGION:
    valueFrom:
      configMapKeyRef:
        name: app-config
        key: region
  LOG_LEVEL: "debug"
  SAMPLE.KEY: "hello"

extraEnvVarsCrossplaneInit: *testEnv
extraEnvVarsRBACManager: *testEnv
EOF

render -f "$TMP_DIR/values.yaml" > "$TMP_DIR/rendered.yaml"

check_env() {
    local deployment="$1"
    local container="$2"

    yq -e "select(.kind == \"Deployment\" and .metadata.name == \"$deployment\") | .spec.template.spec.$container.env" \
        "$TMP_DIR/rendered.yaml" > "$TMP_DIR/env.yaml"

    assert 'map(select(
        .name == "HTTP_PROXY" and
        .valueFrom.secretKeyRef.name == "proxy-secret" and
        .valueFrom.secretKeyRef.key == "proxy-url" and
        .value == null
    )) | length == 1' "$TMP_DIR/env.yaml"

    assert 'map(select(
        .name == "APP_REGION" and
        .valueFrom.configMapKeyRef.name == "app-config" and
        .valueFrom.configMapKeyRef.key == "region" and
        .value == null
    )) | length == 1' "$TMP_DIR/env.yaml"

    assert 'map(select(
        .name == "LOG_LEVEL" and
        .value == "debug" and
        .valueFrom == null
    )) | length == 1' "$TMP_DIR/env.yaml"

    assert 'map(select(
        .name == "SAMPLE_KEY" and
        .value == "hello"
    )) | length == 1' "$TMP_DIR/env.yaml"

    echo "PASS: $deployment $container"
}

check_env "crossplane" "containers[0]"
check_env "crossplane" "initContainers[0]"
check_env "crossplane-rbac-manager" "containers[0]"

# Invalid environment variable configurations.

expect_failure \
    "must contain only valueFrom" \
    --set-json 'extraEnvVarsCrossplane.TEST_ENV={"invalidKey":"test"}'

expect_failure \
    "must be a map" \
    --set-json 'extraEnvVarsCrossplane.TEST_ENV={"valueFrom":"invalid"}'

expect_failure \
    "must not be empty" \
    --set-json 'extraEnvVarsCrossplane.TEST_ENV={"valueFrom":{}}'

echo "PASS: Invalid environment variable configurations"

# Namespace resolution.

namespace_ref='extraEnvVarsCrossplane.POD_NAMESPACE={"valueFrom":{"configMapKeyRef":{"name":"runtime-config","key":"namespace"}}}'

expect_failure \
    "cannot resolve POD_NAMESPACE from valueFrom" \
    --set-json "$namespace_ref"

expect_failure \
    "cannot resolve namespace from environment variable RUNTIME_NAMESPACE" \
    --set-string 'args[0]=--namespace=$(RUNTIME_NAMESPACE)' \
    --set-json 'extraEnvVarsCrossplane.RUNTIME_NAMESPACE={"valueFrom":{"configMapKeyRef":{"name":"runtime-config","key":"namespace"}}}'

echo "PASS: Unresolvable dynamic namespaces rejected"

check_namespace() {
    yq -e 'select(.kind == "Deployment" and .metadata.name == "crossplane-rbac-manager") | .spec.template.spec.containers[0].args' \
        "$TMP_DIR/namespace.yaml" > "$TMP_DIR/args.yaml"

    assert 'map(select(. == "--namespace=runtime-system")) | length == 1' \
        "$TMP_DIR/args.yaml"
}

render \
    --set-json "$namespace_ref" \
    --set-string 'rbacManager.args[0]=--namespace=runtime-system' \
    > "$TMP_DIR/namespace.yaml"

check_namespace

echo "PASS: Explicit RBAC manager namespace"

render \
    --set-string extraEnvVarsCrossplane.POD_NAMESPACE=runtime-system \
    > "$TMP_DIR/namespace.yaml"

check_namespace

echo "PASS: Literal namespace backward compatibility"

echo "All extra environment variable regression tests passed."