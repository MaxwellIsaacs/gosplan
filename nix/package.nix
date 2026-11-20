{
  lib,
  buildGoModule,
  go,
  version,
}:

let
  root = ../.;
  goMod = builtins.readFile (root + "/go.mod");
  # The `go` directive of go.mod, e.g. "1.26.0".
  goLine = builtins.match ".*\ngo ([0-9.]+)\n.*" goMod;
  goMin =
    if goLine == null then
      throw "nix/package.nix: no `go` line found in go.mod"
    else
      builtins.head goLine;
in
assert lib.assertMsg (lib.versionAtLeast go.version goMin)
  "gosplan needs Go >= ${goMin} (go.mod) but nixpkgs has Go ${go.version}: update the nixpkgs input (nix flake update nixpkgs).";

buildGoModule {
  pname = "gosplan";
  inherit version;

  # Only what the Go build and tests read: a docs or Nix edit does not
  # change the source hash, so it does not rebuild the binary.
  src = lib.fileset.toSource {
    inherit root;
    fileset = lib.fileset.unions [
      (root + "/cmd")
      (root + "/internal")
      (root + "/conformance")
      (root + "/testdata")
      (root + "/go.mod")
      (root + "/go.sum")
    ];
  };

  vendorHash = "sha256-6akldGr2jdhn7Jcs06pDqNg8Wq1XiGEIN52naPCVfoI=";

  subPackages = [ "cmd/gosplan" ];

  env.CGO_ENABLED = 0;

  ldflags = [
    "-s"
    "-w"
    "-X main.version=${version}"
  ];

  # The test suite is its own derivation (checks.test).
  doCheck = false;

  meta = {
    description = "Orchestrator for overnight Claude Code runs";
    mainProgram = "gosplan";
    platforms = [ "x86_64-linux" ];
  };
}
