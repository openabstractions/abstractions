#!/bin/sh
# A macOS CI test job's own default and login Keychain, so credential tests
# use the Mac's file-based Keychain store as a person's account does. It runs
# only in a GitHub Actions job: on a person's Mac it would replace their
# default and login Keychain.
#   macos_test_keychain.sh create   makes, unlocks and selects it; records
#                                   what to restore in $GITHUB_ENV
#   macos_test_keychain.sh delete   puts the previous search list, default
#                                   and login Keychain back and deletes it
# The password is made here, kept in no file and printed nowhere.
set -eu
if [ "${GITHUB_ACTIONS:-}" != "true" ] || [ -z "${RUNNER_TEMP:-}" ]; then
    echo "macos_test_keychain: runs only in a GitHub Actions job (GITHUB_ACTIONS=true and RUNNER_TEMP set)" >&2
    exit 1
fi
keychain="$RUNNER_TEMP/oa-test.keychain-db"
unquote() { tr -d '"' | sed 's/^[[:space:]]*//;s/[[:space:]]*$//'; }
# step runs one command and names it when it fails; security exits 1 on some
# failures without printing anything.
step() {
    "$@" || {
        status=$?
        echo "macos_test_keychain: '$1 $2' failed with exit code $status" >&2
        exit "$status"
    }
}
case "${1:-}" in
create)
    previous=$(security list-keychains -d user | unquote | tr '\n' ' ')
    default=$(security default-keychain -d user 2>/dev/null | unquote || true)
    login=$(security login-keychain -d user 2>/dev/null | unquote || true)
    # Recorded first, so delete restores and removes even after a failure
    # below.
    {
        echo "OA_TEST_KEYCHAIN=$keychain"
        echo "OA_TEST_KEYCHAIN_PREVIOUS=$previous"
        echo "OA_TEST_KEYCHAIN_DEFAULT=$default"
        echo "OA_TEST_KEYCHAIN_LOGIN=$login"
    } >> "$GITHUB_ENV"
    password=$(openssl rand -hex 32)
    step security create-keychain -p "$password" "$keychain"
    # No lock timeout and no lock on sleep.
    step security set-keychain-settings "$keychain"
    step security unlock-keychain -p "$password" "$keychain"
    unset password
    # shellcheck disable=SC2086
    step security list-keychains -d user -s "$keychain" $previous
    step security default-keychain -d user -s "$keychain"
    # The credentials store reads the default Keychain. A runner without a
    # login Keychain keeps none, and this one becomes it only where one was set.
    if [ -n "$login" ]; then
        security login-keychain -d user -s "$keychain" ||
            echo "macos_test_keychain: the login Keychain stays $login (exit code $?); the default changed"
    else
        echo "macos_test_keychain: this account has no login Keychain; only the default changes"
    fi
    [ "$(security default-keychain -d user | unquote)" = "$keychain" ] || {
        echo "macos_test_keychain: $keychain is not the default Keychain" >&2
        exit 1
    }
    step security show-keychain-info "$keychain"
    ;;
delete)
    status=0
    # shellcheck disable=SC2086
    security list-keychains -d user -s ${OA_TEST_KEYCHAIN_PREVIOUS:-} || status=1
    if [ -n "${OA_TEST_KEYCHAIN_DEFAULT:-}" ]; then
        security default-keychain -d user -s "$OA_TEST_KEYCHAIN_DEFAULT" || status=1
    fi
    if [ -n "${OA_TEST_KEYCHAIN_LOGIN:-}" ]; then
        security login-keychain -d user -s "$OA_TEST_KEYCHAIN_LOGIN" || status=1
    fi
    if [ -e "$keychain" ]; then
        security delete-keychain "$keychain" || status=1
    fi
    exit "$status"
    ;;
*)
    echo "usage: macos_test_keychain.sh create|delete" >&2
    exit 2
    ;;
esac
