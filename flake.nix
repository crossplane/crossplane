# New to Nix? Start here:
#   Language basics:  https://nix.dev/tutorials/nix-language
#   Flakes intro:     https://zero-to-nix.com/concepts/flakes
{
  description = "Crossplane - The cloud native control plane framework";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-26.05";
    nixpkgs-unstable.url = "github:NixOS/nixpkgs/nixpkgs-unstable";
  };

  outputs =
    {
      self,
      nixpkgs,
      nixpkgs-unstable,
    }:
    let
      # Set by CI to override the auto-generated dev version.
      buildVersion = null;

      # Platforms we build Go binaries for.
      goPlatforms = [
        {
          os = "linux";
          arch = "amd64";
        }
        {
          os = "linux";
          arch = "arm64";
        }
        {
          os = "linux";
          arch = "arm";
        }
        {
          os = "linux";
          arch = "ppc64le";
        }
        {
          os = "darwin";
          arch = "arm64";
        }
        {
          os = "darwin";
          arch = "amd64";
        }
        {
          os = "windows";
          arch = "amd64";
        }
      ];

      # Platforms we build OCI images for (Linux only).
      imagePlatforms = builtins.filter (p: p.os == "linux") goPlatforms;

      # Systems where Nix runs (dev machines, CI).
      supportedSystems = [
        "x86_64-linux"
        "aarch64-linux"
        "x86_64-darwin"
        "aarch64-darwin"
      ];

      # Semantic version for binaries, images, and Helm chart. Uses buildVersion
      # if set by CI, otherwise generates a dev version from git metadata.
      # (self ? shortRev tests if the attribute exists - clean commits have
      # shortRev, uncommitted changes have dirtyShortRev.)
      version =
        if buildVersion != null then
          buildVersion
        else if self ? shortRev then
          "v0.0.0-${builtins.toString self.lastModified}-${self.shortRev}"
        else
          "v0.0.0-${builtins.toString self.lastModified}-${self.dirtyShortRev}";

      # Helpers for per-system outputs.
      forAllSystems = f: nixpkgs.lib.genAttrs supportedSystems (system: forSystem system f);
      forSystem =
        system: f:
        f {
          inherit system;
          pkgs = import nixpkgs {
            inherit system;
            overlays = [
              (_final: prev: {
                # Allow use of pkgs.unstable.<package-name> to pull individual
                # packages from nixpkgs-unstable.
                unstable = import nixpkgs-unstable {
                  inherit (prev.stdenv.hostPlatform) system;
                };
              })
            ];
          };
        };

    in
    {
      # Build outputs (nix build).
      packages = forAllSystems (
        { pkgs, ... }:
        let
          build = import ./nix/build.nix { inherit pkgs self; };
        in
        {
          default = build.release {
            inherit
              version
              goPlatforms
              imagePlatforms
              ;
          };
          # Vendor-dependency derivations, used by `nix run .#tidy` to refresh
          # the hashes in nix/vendor-hashes.nix.
          crossplane-vendor = build.vendor.root;
          crossplane-apis-vendor = build.vendor.apis;
          inherit (pkgs) earthly;
        }
      );

      # CI checks (nix flake check).
      checks = forAllSystems (
        { pkgs, ... }:
        let
          checks = import ./nix/checks.nix { inherit pkgs self; };
        in
        {
          test = checks.test { inherit version; };
          test-apis = checks.testAPIs { inherit version; };
          generate = checks.generate { inherit version; };
          generate-apis = checks.generateAPIs { inherit version; };
          go-lint = checks.goLint { inherit version; };
          go-lint-apis = checks.goLintAPIs { inherit version; };
          helm-lint = checks.helmLint { };
          shell-lint = checks.shellLint { };
          nix-lint = checks.nixLint { };
        }
        // pkgs.lib.optionalAttrs pkgs.stdenv.hostPlatform.isLinux {
          # The scenarios start kube-apiserver, which nixpkgs only builds for
          # Linux.
          test-package-manager = checks.testPackageManager { inherit version; };
        }
      );

      # Development commands (nix run .#<app>).
      apps = forAllSystems (
        { pkgs, ... }:
        let
          build = import ./nix/build.nix { inherit pkgs self; };
          apps = import ./nix/apps.nix { inherit pkgs; };
          nativeArch = if pkgs.stdenv.hostPlatform.isAarch64 then "arm64" else "amd64";
          images = build.images {
            inherit version;
            platforms = imagePlatforms;
          };
        in
        {
          test = apps.test { };
          lint = apps.lint { };
          generate = apps.generate { };
          tidy = apps.tidy { };
          e2e = apps.e2e {
            inherit version;
            inherit (images."linux-${nativeArch}") image;
            bin = build.e2e { inherit version; };
          };
          hack = apps.hack {
            inherit version;
            inherit (images."linux-${nativeArch}") image;
            chart = build.chart { inherit version; };
          };
          unhack = apps.unhack { };
          push-images = apps.pushImages {
            inherit version;
            inherit images;
            platforms = imagePlatforms;
          };
          push-artifacts = apps.pushArtifacts {
            inherit version;
            release = build.release {
              inherit version goPlatforms imagePlatforms;
            };
          };
          promote-images = apps.promoteImages { };
          promote-artifacts = apps.promoteArtifacts { };
          stream-image = apps.streamImage {
            imageArgs = build.imageArgs {
              inherit version;
              arch = nativeArch;
            };
          };
        }
      );

      # Development shell (nix develop).
      devShells = forAllSystems (
        { pkgs, ... }:
        {
          default = pkgs.mkShell {
            buildInputs = [
              pkgs.coreutils
              pkgs.gnused
              pkgs.ncurses
              pkgs.unstable.go_1_26
              pkgs.golangci-lint
              pkgs.kubectl
              pkgs.kubernetes-helm
              pkgs.kind
              pkgs.docker-client
              pkgs.gotestsum
              pkgs.awscli2

              # Code generation
              pkgs.buf
              pkgs.helm-docs
              pkgs.goverter
              pkgs.protoc-gen-go
              pkgs.protoc-gen-go-grpc
              pkgs.kubernetes-controller-tools

              # Nix
              pkgs.nixfmt
            ];

            shellHook = ''
              # Lets go test start an API server, for tests that use envtest.
              # nixpkgs only builds kube-apiserver for Linux.
              ${pkgs.lib.optionalString pkgs.stdenv.hostPlatform.isLinux "export KUBEBUILDER_ASSETS=${
                import ./nix/envtest.nix { inherit pkgs; }
              }"}

              export PS1='\[\033[38;2;243;128;123m\][cros\[\033[38;2;255;205;60m\]spla\[\033[38;2;53;208;186m\]ne]\[\033[0m\] \w \$ '

              source <(kubectl completion bash 2>/dev/null)
              source <(helm completion bash 2>/dev/null)
              source <(kind completion bash 2>/dev/null)

              alias k=kubectl

              echo "Crossplane development shell ($(go version | cut -d' ' -f3))"
              echo ""
              echo "  nix run .#test          nix run .#generate"
              echo "  nix run .#lint          nix run .#tidy"
              echo "  nix run .#e2e           nix run .#hack"
              echo "  nix run .#stream-image | docker load"
              echo ""
              echo "  nix build               nix flake check"
              echo ""
            '';
          };
        }
      );
    };
}
