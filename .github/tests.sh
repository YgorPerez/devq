#!/usr/bin/env bash
# Splits the tests over the jobs of CI.
#
#   tests.sh plan                           prints the jobs, as a JSON list
#   tests.sh run <package> <part> <parts>   runs one of them
#
# The packages come from go list, and a part takes every <parts>-th test of what
# the package itself lists, so no test can be without a job.
set -euo pipefail
shopt -s inherit_errexit
export LC_ALL=C

most=35 # tests in one part

list() { # the tests of a package, one per line
  local all
  all=$(go test -list . "$1")
  grep -E '^(Test|Example|Fuzz)' <<<"$all" || { echo "$1 lists no test" >&2; return 1; }
}

plan() {
  local module packages package tests count parts part os
  module=$(go list -m)
  # A file may be for one system only.
  packages=$(for os in linux windows; do
    GOOS=$os go list -f '{{if or .TestGoFiles .XTestGoFiles}}{{.ImportPath}}{{end}}' ./...
  done)
  packages=$(sort -u <<<"$packages")
  [ -n "$packages" ] || { echo "no package has tests" >&2; exit 1; }
  for package in $packages; do
    tests=$(list "$package")
    count=$(wc -l <<<"$tests")
    parts=$(((count + most - 1) / most))
    for os in ubuntu-latest windows-latest; do
      for part in $(seq "$parts"); do
        printf '{"os":"%s","package":"%s","part":%d,"parts":%d}\n' "$os" "${package#"$module"/}" "$part" "$parts"
      done
    done
  done | jq -cs .
}

run() {
  local tests
  tests=$(list "./$1" | tr -d '\r' | awk -v part="$2" -v parts="$3" 'NR % parts == part % parts')
  [ -n "$tests" ] || { echo "part $2 of $3 of $1 has no test" >&2; exit 1; }
  echo "$tests"
  # Shorter than the job's limit, so that a test that hangs is named.
  go test -count=1 -timeout 6m -run "^($(paste -sd '|' <<<"$tests"))\$" "./$1"
}

"$@"
