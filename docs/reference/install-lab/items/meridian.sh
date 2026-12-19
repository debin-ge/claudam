set -eu
npm install -g @rynfar/meridian @anthropic-ai/claude-code \
  --allow-scripts=@rynfar/meridian,@anthropic-ai/claude-code
meridian --version
claude --version
# Start it once with a throwaway home, so nothing is left in /root.
h=$(mktemp -d)
HOME=$h meridian >"$h/run.log" 2>&1 &
pid=$!
i=0
until HOME=$h meridian status >/dev/null 2>&1 &&
	[ "$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:3456/livez)" = 200 ]; do
	i=$((i + 1))
	if [ "$i" -ge 30 ]; then
		kill "$pid" 2>/dev/null || true
		cat "$h/run.log"
		echo "meridian did not come up"
		exit 1
	fi
	sleep 1
done
echo "meridian came up after ${i}s"
kill "$pid"
wait "$pid" 2>/dev/null || true
rm -rf "$h"
# The download cache is not needed once both packages are in place.
npm cache clean --force
