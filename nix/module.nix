self:
{ lib, ... }:
{
  options.programs.gosplan.enable = lib.mkEnableOption "Gosplan";
}
