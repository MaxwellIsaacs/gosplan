{
  self,
  pkgs,
  nixpkgs,
}:
pkgs.runCommand "gosplan-module-eval-stub" { } "touch $out"
