self:
{
  config,
  lib,
  pkgs,
  ...
}:
let
  cfg = config.programs.gosplan;
  inherit (pkgs.stdenv.hostPlatform) system;
  toml = pkgs.formats.toml { };
  budgetPath = "/etc/gosplan/budget.toml";
  hasSettings = cfg.settings != { };

  mkWrapper =
    claudePackage: name:
    pkgs.callPackage ../nix/wrapper.nix (
      {
        gosplan-unwrapped = cfg.package;
        inherit claudePackage name;
      }
      // lib.optionalAttrs hasSettings { budgetConfig = budgetPath; }
    );

  validModes = [
    "off"
    "observe"
    "enforce"
  ];
in
{
  options.programs.gosplan = {
    enable = lib.mkEnableOption "Gosplan, an orchestrator for overnight Claude Code runs";

    package = lib.mkOption {
      type = lib.types.package;
      default = self.packages.${system}.gosplan-unwrapped;
      defaultText = lib.literalExpression "gosplan.packages.\${pkgs.stdenv.hostPlatform.system}.gosplan-unwrapped";
      description = "The Gosplan build to wrap (the unwrapped binary).";
    };

    claudePackage = lib.mkOption {
      type = lib.types.package;
      default = self.packages.${system}.claude;
      defaultText = lib.literalExpression "gosplan.packages.\${pkgs.stdenv.hostPlatform.system}.claude";
      description = "The `claude` that every `gosplan run` uses by default (exported as GOSPLAN_CLAUDE).";
    };

    canaryClaudePackage = lib.mkOption {
      type = lib.types.nullOr lib.types.package;
      default = null;
      description = ''
        When set, also install `gosplan-canary`: identical to `gosplan`
        except that its default `claude` is this package. Must differ from
        `claudePackage`.
      '';
    };

    settings = lib.mkOption {
      type = toml.type;
      default = { };
      example = lib.literalExpression ''
        {
          budget.mode = "observe";
        }
      '';
      description = ''
        The contents of Gosplan's budget config file, written to
        `/etc/gosplan/budget.toml` when non-empty; the wrappers then default
        `GOSPLAN_BUDGET_CONFIG` to that path. Every key lives under the
        `budget` table and `budget.mode` (`off`, `observe` or `enforce`) is
        required.
      '';
    };
  };

  config = lib.mkIf cfg.enable {
    assertions = [
      {
        assertion =
          !hasSettings
          ||
            ((cfg.settings.budget or { }).mode or null) != null && lib.elem cfg.settings.budget.mode validModes;
        message = "programs.gosplan.settings.budget must set mode to off, observe or enforce (a budget config file must set budget.mode)";
      }
      {
        assertion = cfg.canaryClaudePackage == null || cfg.canaryClaudePackage != cfg.claudePackage;
        message = "programs.gosplan.canaryClaudePackage must differ from programs.gosplan.claudePackage";
      }
    ];

    environment.systemPackages = [
      (mkWrapper cfg.claudePackage "gosplan")
    ]
    ++ lib.optional (cfg.canaryClaudePackage != null) (
      mkWrapper cfg.canaryClaudePackage "gosplan-canary"
    );

    environment.etc = lib.mkIf hasSettings {
      "gosplan/budget.toml".source = toml.generate "budget.toml" cfg.settings;
    };
  };
}
