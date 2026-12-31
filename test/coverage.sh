#!/bin/sh
# Runs the unit tests and reports their statement coverage as Markdown on stdout.
# Fails if the total is below the minimum.
#
# usage: test/coverage.sh [base commit to compare with]
set -eu
cd "$(dirname "$0")/.."

minimum=90 # percent
base=${1:-}

tmp=$(mktemp -d)
cleanup() {
    git worktree remove --force "$tmp/base" 2>/dev/null || true
    rm -rf "$tmp"
}
trap cleanup EXIT

# measure writes "<file> <covered> <statements>" lines, and one for "total", for
# the module in the current directory. With -coverpkg every package's tests
# report on all packages, so a block counts as covered if any of them ran it.
measure() {
    go test -count=1 -coverpkg=./... -coverprofile="$tmp/profile" ./... >&2
    awk -v module="$(go list -m)/" '
        NR == 1 { next } # mode
        { size[$1] = $2; if ($3 > 0) hit[$1] = 1 }
        END {
            for (block in size) {
                file = block
                sub(/:[^:]*$/, "", file)
                if (index(file, module) == 1) file = substr(file, length(module) + 1)
                all[file] += size[block]; all["total"] += size[block]
                if (block in hit) { covered[file] += size[block]; covered["total"] += size[block] }
            }
            for (file in all) print file, covered[file] + 0, all[file]
        }' "$tmp/profile" | sort
}

measure > "$tmp/head.txt"
: > "$tmp/base.txt"
if [ -n "$base" ]; then
    git worktree add --quiet --detach "$tmp/base" "$base" >&2
    # A base that does not build or pass must not fail this change.
    (cd "$tmp/base" && measure) > "$tmp/base.txt" || : > "$tmp/base.txt"
fi

awk -v minimum="$minimum" '
    function percent(c, n) { return n ? 100 * c / n : 100 }
    function change(file, now,    d) {
        if (!compare) return "–"
        if (!(file in old)) return "new"
        d = now - old[file]
        return (d > -0.05 && d < 0.05) ? "±0.0" : sprintf("%+.1f", d)
    }
    FILENAME == ARGV[1] { old[$1] = percent($2, $3); compare = 1; next }
    {
        now = percent($2, $3)
        row = sprintf("%.1f%% | %s |", now, change($1, now))
        if ($1 == "total") { total = now; totalrow = "| **Total** | " row }
        else rows = rows "| `" $1 "` | " row "\n"
    }
    END {
        ok = total >= minimum
        printf "### %s Test coverage: %.1f%%\n\n", ok ? "✅" : "❌", total
        if (ok) printf "The minimum is %d%%.\n\n", minimum
        else printf "**This is below the minimum of %d%%.** Add tests for the new code.\n\n", minimum
        printf "| File | Coverage | Change |\n|---|---:|---:|\n%s%s\n", rows, totalrow
        exit !ok
    }' "$tmp/base.txt" "$tmp/head.txt"
