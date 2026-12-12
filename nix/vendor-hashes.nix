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
  root = "sha256-bp2xiWO/7qc2BFRCcR6kW6ggEDYizSdA/U3FtIax/ek=";

  # apis module: github.com/crossplane/crossplane/apis/v2
  apis = "sha256-d87o9t8J9SwT3oqPzIIpnqE+JuUPjyaih8qgXldUkek=";
}
