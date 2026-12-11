# Go vendor hashes for buildGoModule, one per Go module.
#
# This file is the buildGoModule equivalent of the old gomod2nix.toml files: it
# pins the hash of each module's vendored dependencies so builds stay
# reproducible inside the Nix sandbox.
#
# Regenerate after changing Go dependencies with:
#
#   nix run .#tidy
#
# (tidy runs `go mod tidy` and then rewrites the hashes below. Don't edit them
# by hand.)
{
  # Root module: github.com/crossplane/crossplane/v2
  root = "sha256-W27RxuxBD2uYV/Mv1kEhoWrFfAEn4I+uotPR07HHVU0=";

  # apis module: github.com/crossplane/crossplane/apis/v2
  apis = "sha256-uGQ6r0Mhw7BKOfcQKh+QZ9tXkmpy7W5WoDGe3kdg05U=";
}
