{
  mkShell,
  go,
  gopls,
  git,
  sqlite,
  gcc,
  claudePackage,
}:

mkShell {
  packages = [
    go
    gopls
    git
    # The tamper tests exec the sqlite3 CLI.
    sqlite
    # go test -race needs cgo.
    gcc
    claudePackage
  ];
}
