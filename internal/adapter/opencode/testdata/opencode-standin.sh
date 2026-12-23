#!/bin/sh
# A stand-in for opencode in the adapter's tests, never OpenCode itself. It
# writes its arguments, then its environment, to $STANDIN_RECORD, and
# answers as $STANDIN_ANSWER says: for service start, "fail" fails as an
# invalid service.json does, anything else prints a server's URL; for api,
# "true" or "false" is whether it interrupted, "404" fails as OpenCode's
# API does for no such session, and "big" writes more than attn reads.
{ echo "$*"; env; } > "$STANDIN_RECORD"
case "$1 $STANDIN_ANSWER" in
"service fail")
	echo "Invalid service config at /Users/test/.local/state/opencode/service.json: bad port" >&2
	exit 1 ;;
"service "*)
	echo "http://127.0.0.1:4096" ;;
"api true")
	echo '{"interrupted":true}' ;;
"api false")
	echo '{"interrupted":false}' ;;
"api 404")
	echo "HTTP 404" >&2
	exit 1 ;;
"api big")
	head -c 5000 /dev/zero | tr '\0' x ;;
esac
