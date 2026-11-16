{
  self,
  pkgs,
  nixpkgs,
}:
let
  inherit (pkgs) lib;
  system = "x86_64-linux";
  sp = self.packages.${system};
  # claude and claude-canary are separate flake inputs, but while they are
  # locked to the same rev they are the same store path, and the module
  # rightly rejects canary == claude. Case 4 needs a distinct canary, so in
  # that situation use a deliberately different derivation (evaluation only).
  canaryPkg =
    if sp.claude-canary != sp.claude then
      sp.claude-canary
    else
      sp.claude-canary.overrideAttrs (_: {
        env.GOSPLAN_MODULE_EVAL_DISTINCT_CANARY = "1";
      });
  budgetPath = "/etc/gosplan/budget.toml";
  badMsg = "programs.gosplan.settings.budget must set mode to off, observe or enforce (a budget config file must set budget.mode)";
  canaryMsg = "programs.gosplan.canaryClaudePackage must differ from programs.gosplan.claudePackage";

  evalCase =
    case:
    (nixpkgs.lib.nixosSystem {
      inherit system;
      modules = [
        self.nixosModules.default
        {
          boot.loader.grub.enable = false;
          fileSystems."/" = {
            device = "none";
            fsType = "tmpfs";
          };
          system.stateVersion = nixpkgs.lib.trivial.release;
        }
        { programs.gosplan = case; }
      ];
    }).config;

  fact = name: cond: if cond then "ok: ${name}\n" else throw "module-eval fact failed: ${name}";

  pkgNames = c: map (p: p.name or "") c.environment.systemPackages;
  gosplanPkgs =
    c: lib.filter (p: lib.hasPrefix "gosplan" (p.name or "")) c.environment.systemPackages;
  byMain = c: main: lib.findFirst (p: (p.meta.mainProgram or "") == main) null (gosplanPkgs c);
  failed = c: map (a: a.message) (lib.filter (a: !a.assertion) c.assertions);

  budget = {
    budget = {
      mode = "observe";
      model_families = [
        "opus"
        "sonnet"
      ];
    };
  };

  off = evalCase { enable = false; };
  on = evalCase {
    enable = true;
    settings = budget;
  };
  noMode = evalCase {
    enable = true;
    settings.budget.model_families = [ "opus" ];
  };
  canary = evalCase {
    enable = true;
    canaryClaudePackage = canaryPkg;
  };
  sameCanary = evalCase {
    enable = true;
    canaryClaudePackage = sp.claude;
  };

  onGosplan = byMain on "gosplan";
  canaryGosplan = byMain canary "gosplan";
  canaryCanary = byMain canary "gosplan-canary";

  facts = lib.concatStrings [
    # Case 1
    (fact "1: disabled installs no gosplan* package" (gosplanPkgs off == [ ]))
    (fact "1: disabled has no etc gosplan/budget.toml" (!(off.environment.etc ? "gosplan/budget.toml")))
    # Case 2
    (fact "2: enabled installs exactly one gosplan" (
      onGosplan != null && lib.length (gosplanPkgs on) == 1
    ))
    (fact "2: etc gosplan/budget.toml present" (on.environment.etc ? "gosplan/budget.toml"))
    (fact "2: enabled with mode observe has no failing assertion" (failed on == [ ]))
    (fact "2: wrapped gosplan passthru.claudePackage is the pinned claude" (
      onGosplan.passthru.claudePackage == sp.claude
    ))
    # Case 3
    (fact "3: budget without mode fails the mode assertion with its message" (
      failed noMode == [ badMsg ]
    ))
    # Case 4
    (fact "4: canary set installs both gosplan and gosplan-canary" (
      canaryGosplan != null && canaryCanary != null && lib.length (gosplanPkgs canary) == 2
    ))
    (fact "4: gosplan-canary passthru.claudePackage is the canary package" (
      canaryCanary.passthru.claudePackage == canaryPkg
    ))
    (fact "4: gosplan keeps the default claude when canary is set" (
      canaryGosplan.passthru.claudePackage == sp.claude
    ))
    (fact "4: distinct canary has no failing assertion" (failed canary == [ ]))
    # Case 5
    (fact "5: canary equal to claudePackage fires the canary assertion" (
      failed sameCanary == [ canaryMsg ]
    ))
  ];

  etcSource = on.environment.etc."gosplan/budget.toml".source;
in
pkgs.runCommand "gosplan-module-eval"
  {
    nativeBuildInputs = [
      pkgs.jq
      pkgs.remarshal
    ];
    inherit facts etcSource;
    wrapper = onGosplan;
    wantClaude = lib.getExe sp.claude;
    wantJson = builtins.toJSON budget;
    passAsFile = [
      "facts"
      "wantJson"
    ];
  }
  ''
    cp "$factsPath" $out
    fail() { echo "module-eval fact failed: $1" >&2; exit 1; }

    # Case 2: the TOML round-trips to the attrset given. Compared here, not
    # at eval time, so no import-from-derivation is needed.
    got=$(toml2json < "$etcSource" | jq -S .)
    want=$(jq -S . < "$wantJsonPath")
    [ "$got" = "$want" ] || fail "2: generated budget.toml equals the settings given"
    echo "ok: 2: generated budget.toml equals the settings given" >> $out

    # Case 2: the wrapper binary embeds the budget path and the claude path.
    bin=$wrapper/bin/gosplan
    grep -aqF ${budgetPath} "$bin" || fail "2: wrapper contains ${budgetPath}"
    echo "ok: 2: wrapper contains ${budgetPath}" >> $out
    grep -aqF "$wantClaude" "$bin" || fail "2: wrapper contains the claude binary path"
    echo "ok: 2: wrapper contains the claude binary path $wantClaude" >> $out
  ''
