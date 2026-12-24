#!/usr/bin/env bash
# Copies the Bahi contract from the platform repository into api/, or checks
# that the copy is unchanged. api/PIN names the commit or tag.
#
#   scripts/contract.sh update
#   scripts/contract.sh check
#
# CONTRACT_REPO may name a local clone instead, to try a commit that has not
# been pushed.
set -euo pipefail
cd "$(dirname "$0")/.."

repo=${CONTRACT_REPO:-https://github.com/pixmania2/money-stack-platform}
path=contracts/bahi/v1
own=(PIN README.md embed.go) # files in api/ that belong to this repository

pin=$(grep -v '^#' api/PIN)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

git -C "$tmp" init -q --bare repo.git
git -C "$tmp/repo.git" fetch -q --depth 1 "$repo" "$pin"
mkdir "$tmp/contract"
git -C "$tmp/repo.git" archive "FETCH_HEAD:$path" | tar -x -C "$tmp/contract"

case "${1:-}" in
update)
	keep=()
	for f in "${own[@]}"; do keep+=(! -name "$f"); done
	find api -mindepth 1 -maxdepth 1 "${keep[@]}" -exec rm -rf {} +
	cp -R "$tmp/contract/." api/
	echo "api/ is now the contract at $pin"
	;;
check)
	exclude=()
	for f in "${own[@]}"; do exclude+=("--exclude=$f"); done
	if ! diff -ru "${exclude[@]}" "$tmp/contract" api; then
		echo "api/ differs from the contract at $pin." >&2
		echo "The contract is changed in money-stack-platform, never here. See api/README.md." >&2
		exit 1
	fi
	echo "api/ matches the contract at $pin"
	;;
*)
	echo "usage: $0 update|check" >&2
	exit 2
	;;
esac
