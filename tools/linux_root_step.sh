#!/usr/bin/env bash
# Runs a Linux test command with the fixture placer: a root program that
# places fixture programs in a folder below /var/cache that root alone can
# change, and removes that folder when the command ends.
#
#   scripts/linux_root_step.sh -- go test ./serve/...
#       as an ordinary user with password-free sudo
#   scripts/linux_root_step.sh --user NAME -- go test ./serve/...
#       as root; the command runs as NAME
#
# Tests find the placer through OA_TEST_ROOT_STEP. Without it they say
# "not run: no root step".
set -euo pipefail

user=""
if [ "${1:-}" = "--user" ]; then
	user="$2"
	shift 2
fi
[ "${1:-}" = "--" ] && shift
[ "$#" -gt 0 ] || { echo "usage: $0 [--user NAME] -- command..." >&2; exit 2; }

here="$(cd "$(dirname "$0")/.." && pwd)"
# serve requires the identity module, here and in the public tree.
placer_pkg=github.com/openabstractions/abstraction-identity/go/trustedpath/trustedpathtest/placer
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
if [ "$(id -u)" = 0 ]; then
	[ -n "$user" ] || { echo "as root, name the tests' user with --user" >&2; exit 2; }
	uid="$(id -u "$user")"
	as_root=()
	# The user's own runtime folder, never root's.
	runtime_dir=(-u XDG_RUNTIME_DIR)
	[ -d "/run/user/$uid" ] && runtime_dir=(XDG_RUNTIME_DIR="/run/user/$uid")
	as_user=(runuser -u "$user" -- env "${runtime_dir[@]}")
	chown "$user" "$work"
	"${as_user[@]}" env -C "$here/serve" go build -o "$work/placer" "$placer_pkg"
else
	uid="$(id -u)"
	as_root=(sudo -n)
	as_user=()
	(cd "$here/serve" && go build -o "$work/placer" "$placer_pkg")
fi

# Root runs its own copy of the placer, in a folder root made; the build
# folder belongs to the tests' user, who could swap the file before exec.
bin="$("${as_root[@]}" mktemp -d /var/cache/oa-placer-XXXXXXXX)"
endpoint=""
cleanup() {
	# The placer removes its folder when it ends; a killed placer leaves it,
	# and root removes it here. Only names this step made are removed.
	# A name with a ".." part could leave /var/cache; it is never removed.
	case "$endpoint" in
		*..*) ;;
		/var/cache/oa-fixtures-*/placer.ipc) "${as_root[@]}" rm -rf -- "$(dirname "$endpoint")" ;;
	esac
	"${as_root[@]}" rm -rf -- "$bin"
	rm -rf "$work"
}
trap cleanup EXIT
"${as_root[@]}" install -o root -g root -m 0755 "$work/placer" "$bin/placer"

coproc PLACER { exec "${as_root[@]}" "$bin/placer" -uid "$uid"; }
placer_pid=$PLACER_PID
exec {to_placer}>&"${PLACER[1]}"
if ! read -r endpoint <&"${PLACER[0]}"; then
	echo "the root step did not start" >&2
	exit 1
fi
status=0
"${as_user[@]}" env OA_TEST_ROOT_STEP="$endpoint" "$@" || status=$?
exec {to_placer}>&-
# A placer that already ended has no coproc pipe left to close.
[ -n "${PLACER[1]:-}" ] && eval "exec ${PLACER[1]}>&-"
wait "$placer_pid" || true
exit "$status"
