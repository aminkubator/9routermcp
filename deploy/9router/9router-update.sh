#!/bin/sh
# Install the newest 9router with pnpm, restart the service, and only once the
# new version answers, prune old versions from the pnpm store. Rolls back when
# the new version does not come up.
set -eu
URL=${NINEROUTER_URL:-http://127.0.0.1:20128}

installed() {
	pnpm ls -g --depth 0 --json | node -e 'let s="";process.stdin.on("data",d=>s+=d).on("end",()=>{const g=[].concat(JSON.parse(s))[0];console.log(g.dependencies["9router"].version)})'
}
running() { curl -fsS -m 5 "$URL/api/version" 2>/dev/null | sed -n 's/.*"currentVersion":"\([^"]*\)".*/\1/p'; }
wait_for() { # version
	i=0
	while [ $i -lt 60 ]; do
		[ "$(running)" = "$1" ] && return 0
		i=$((i + 1)); sleep 2
	done
	return 1
}

cur=$(installed)
latest=$(pnpm view 9router version)
if [ "$cur" = "$latest" ]; then
	echo "9router $cur is the latest"
	# a manual "pnpm add -g" may have installed a version the service has not loaded yet
	[ "$(running)" = "$cur" ] || systemctl --user restart 9router
	exit 0
fi

echo "updating 9router $cur -> $latest"
pnpm add -g "9router@$latest"
systemctl --user restart 9router
if wait_for "$latest"; then
	# the update already succeeded; a prune error (e.g. a root-owned cache file) must not mark it failed
	pnpm store prune || echo "warning: pnpm store prune failed, old versions may remain" >&2
	echo "9router $latest running"
else
	echo "9router $latest did not come up; rolling back to $cur" >&2
	pnpm add -g "9router@$cur"
	systemctl --user restart 9router
	exit 1
fi
