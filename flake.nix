{
  description = "Gosplan: an orchestrator for overnight Claude Code runs";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
    # Same repo, locked separately: `nix flake update claude-code-canary`
    # bumps the canary alone. Upstream's flake.nix has a `nixpkgs` input,
    # so both follow ours.
    claude-code = {
      url = "github:sadjow/claude-code-nix";
      inputs.nixpkgs.follows = "nixpkgs";
    };
    claude-code-canary = {
      url = "github:sadjow/claude-code-nix";
      inputs.nixpkgs.follows = "nixpkgs";
    };
  };

  outputs =
    {
      self,
      nixpkgs,
      claude-code,
      claude-code-canary,
    }:
    let
      system = "x86_64-linux";
      pkgs = nixpkgs.legacyPackages.${system};
      inherit (pkgs) lib;

      version = "0.2.0-" + (self.shortRev or "dirty");

      claude = claude-code.packages.${system}.default;
      claude-canary = claude-code-canary.packages.${system}.default;

      gosplan-unwrapped = pkgs.callPackage ./nix/package.nix { inherit version; };

      mkWrapper =
        claudePackage: name:
        pkgs.callPackage ./nix/wrapper.nix {
          inherit gosplan-unwrapped claudePackage name;
        };

      gosplan = mkWrapper claude "gosplan";
      gosplan-canary = mkWrapper claude-canary "gosplan-canary";

      # Runs the wrapped `version --json` and asserts the claude pin.
      assertPin = wrapped: claudePackage: ''
        json=$(${lib.getExe wrapped} version --json)
        echo "$json"
        got=$(echo "$json" | jq -r .claude)
        src=$(echo "$json" | jq -r .claude_source)
        want=${lib.getExe claudePackage}
        if [ "$got" != "$want" ]; then
          echo "${wrapped.name}: claude is $got, want $want" >&2
          exit 1
        fi
        if [ "$src" != "env" ]; then
          echo "${wrapped.name}: claude_source is $src, want env" >&2
          exit 1
        fi
      '';
    in
    {
      packages.${system} = {
        inherit
          gosplan-unwrapped
          claude
          claude-canary
          gosplan
          gosplan-canary
          ;
        default = gosplan;
      };

      overlays.default = final: prev: {
        gosplan-unwrapped = final.callPackage ./nix/package.nix { inherit version; };
        gosplan = final.callPackage ./nix/wrapper.nix {
          claudePackage = claude-code.packages.${final.stdenv.hostPlatform.system}.default;
        };
      };

      devShells.${system}.default = pkgs.callPackage ./nix/devshell.nix {
        claudePackage = claude;
      };

      nixosModules.default = import ./nix/module.nix self;

      # At the locked rev `nixfmt-rfc-style` is a deprecated alias of this.
      formatter.${system} = pkgs.nixfmt;

      checks.${system} = {
        build = gosplan;

        static =
          pkgs.runCommand "gosplan-static-check"
            {
              nativeBuildInputs = [ pkgs.file ];
            }
            ''
              bin=${lib.getExe gosplan-unwrapped}
              info=$(file -L "$bin")
              echo "$info"
              case "$info" in
                *"statically linked"*) ;;
                *) echo "not statically linked: $info" >&2; exit 1 ;;
              esac
              got=$("$bin" version)
              if [ "$got" != "${version}" ]; then
                echo "gosplan version printed '$got', want '${version}'" >&2
                exit 1
              fi
              touch $out
            '';

        vet = gosplan-unwrapped.overrideAttrs (old: {
          pname = "gosplan-vet";
          # Run in the configured build sandbox (vendored deps in place),
          # instead of compiling.
          buildPhase = ''
            runHook preBuild
            # gofmt -l . over the repo's own sources; vendor/ is the
            # module cache buildGoModule put in place, not ours.
            unformatted=$(find . -path ./vendor -prune -o -name '*.go' -print | xargs gofmt -l)
            if [ -n "$unformatted" ]; then
              echo "gofmt -l reports unformatted files:" >&2
              echo "$unformatted" >&2
              exit 1
            fi
            go vet ./...
            runHook postBuild
          '';
          doCheck = false;
          installPhase = "touch $out";
        });

        # The Go tests run inside bubblewrap: cmd/gosplan's fake worker
        # scripts start with `#!/usr/bin/env bash`, and the Nix build
        # sandbox has no /usr/bin/env. bwrap gives the tests a view with
        # coreutils' env bound read-only at /usr/bin/env. That needs
        # unprivileged user namespaces in the builder; the probe below
        # fails the check with one clear line when they are missing.
        test = gosplan-unwrapped.overrideAttrs (old: {
          pname = "gosplan-test";
          doCheck = true;
          nativeCheckInputs = with pkgs; [
            git
            sqlite
            bash
            coreutils
            bubblewrap
          ];
          checkPhase = ''
            runHook preCheck
            export HOME=$TMPDIR
            sandbox=(
              bwrap
              --ro-bind /nix /nix
              --bind "$NIX_BUILD_TOP" "$NIX_BUILD_TOP"
              --bind /tmp /tmp
              --ro-bind /bin /bin
              --ro-bind /etc /etc
              --dev /dev
              --proc /proc
              --ro-bind ${pkgs.coreutils}/bin/env /usr/bin/env
              --chdir "$PWD"
            )
            if ! "''${sandbox[@]}" true; then
              echo "checks.test needs unprivileged user namespaces in the Nix build sandbox" >&2
              exit 1
            fi
            # Ten sandbox tests need a real host and cannot pass in the Nix
            # build sandbox, nested in the bwrap above: the pasta network
            # (pasta, nft), systemd scopes, a host socket to hide, a PID
            # namespace of their own to kill, ps, and a build dir that is
            # not visible. They run on a host: `go test ./...` and
            # conformance/run.sh (docs/nix.md, Checks).
            hostOnly='^(TestIroncladNoHostSockets|TestIroncladNetNoInbound|TestIroncladVerifyNetPasta|TestIroncladVerifyKillsEscapedChild|TestIroncladNetPastaBlocksHost|TestIroncladTasksLimit|TestSandboxKillsEscapedChild|TestProbeViewHidden|TestProbeViewNewSession|TestProbeKillBwrapSIGKILL)$'
            "''${sandbox[@]}" go test -count=1 -timeout 30m -skip "$hostOnly" ./...
            runHook postCheck
          '';
        });

        pin =
          pkgs.runCommand "gosplan-pin-check"
            {
              nativeBuildInputs = [ pkgs.jq ];
            }
            ''
              ${assertPin gosplan claude}
              ${assertPin gosplan-canary claude-canary}
              touch $out
            '';

        module-eval = import ./nix/checks/module-eval.nix {
          inherit self pkgs nixpkgs;
        };
      };
    };
}
