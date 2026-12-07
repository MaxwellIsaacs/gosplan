{
  lib,
  symlinkJoin,
  makeBinaryWrapper,
  git,
  gosplan-unwrapped,
  claudePackage,
  name ? "gosplan",
  budgetConfig ? null,
}:

symlinkJoin {
  name = "${name}-${gosplan-unwrapped.version}";
  paths = [ ];
  nativeBuildInputs = [ makeBinaryWrapper ];
  postBuild = ''
    mkdir -p $out/bin
    makeBinaryWrapper ${lib.getExe gosplan-unwrapped} $out/bin/${name} \
      --set-default GOSPLAN_CLAUDE ${lib.getExe claudePackage} \
      --prefix PATH : ${lib.makeBinPath [ git ]}${
        lib.optionalString (
          budgetConfig != null
        ) " \\\n      --set-default GOSPLAN_BUDGET_CONFIG ${budgetConfig}"
      }
  '';
  passthru = {
    inherit claudePackage;
    unwrapped = gosplan-unwrapped;
  };
  meta = gosplan-unwrapped.meta // {
    mainProgram = name;
  };
}
