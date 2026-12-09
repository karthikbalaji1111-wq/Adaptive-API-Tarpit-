#!/usr/bin/env bash
# Starts a two replica ClickHouse cluster named "tarpit" on this host, on
# ports 9501 and 9502, for the replication tests. Stop it with
# "scripts/clickhouse-cluster.sh down".
set -euo pipefail

image="${CLICKHOUSE_IMAGE:-clickhouse/clickhouse-server:25.8}"
dir="$(cd "$(dirname "$0")/../deploy/clickhouse-cluster" && pwd)"

if [[ "${1:-up}" == "down" ]]; then
	docker rm -f tarpit-ch1 tarpit-ch2 >/dev/null 2>&1 || true
	exit 0
fi

for n in 1 2; do
	docker run -d --name "tarpit-ch$n" --network host \
		--ulimit "nofile=${CLICKHOUSE_NOFILE:-262144}:${CLICKHOUSE_NOFILE:-262144}" \
		-v "$dir/common.xml:/etc/clickhouse-server/config.d/cluster.xml:ro" \
		-v "$dir/node$n.xml:/etc/clickhouse-server/config.d/node.xml:ro" \
		"$image" >/dev/null
done

# Wait until both answer and the cluster can run DDL through Keeper.
for _ in $(seq 1 60); do
	if docker exec tarpit-ch1 clickhouse-client --port 9501 -q "SELECT 1" >/dev/null 2>&1 &&
		docker exec tarpit-ch2 clickhouse-client --port 9502 -q "SELECT 1" >/dev/null 2>&1 &&
		docker exec tarpit-ch1 clickhouse-client --port 9501 -q "SELECT count() FROM system.zookeeper WHERE path = '/'" >/dev/null 2>&1; then
		echo "ClickHouse cluster tarpit is up on 127.0.0.1:9501 and 127.0.0.1:9502"
		exit 0
	fi
	sleep 1
done
echo "ClickHouse cluster did not come up" >&2
docker logs tarpit-ch1 2>&1 | tail -20 >&2
exit 1
