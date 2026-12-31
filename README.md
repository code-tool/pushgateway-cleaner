# pushgateway-cleaner

Deletes [Pushgateway](https://github.com/prometheus/pushgateway) groups that have
not been pushed to for a given time. Runs once and exits; schedule it with a CronJob.

A Go replacement for the archived
[jorinvo/prometheus-pushgateway-cleaner](https://github.com/jorinvo/prometheus-pushgateway-cleaner).

```sh
pushgateway-cleaner --metric-url=http://pushgateway:9091/metrics --dry-run
```

| Flag | Default | Description |
|---|---|---|
| `--metric-url` | required | Pushgateway URL, must end with `/metrics` |
| `--expiration-in-minutes` | `60` | Delete groups last pushed longer ago than this |
| `--basic-auth` | | `user:password`; prefer the `PUSHGATEWAY_BASIC_AUTH` environment variable |
| `--dry-run` | `false` | Only log what would be deleted |
| `--version` | | Print version and exit |

Groups are listed through `/api/v1/metrics`, so that endpoint must be reachable
next to `/metrics`.

Exit codes: `0` success, `1` listing or at least one deletion failed (the
remaining groups are still processed), `2` invalid arguments.

Not carried over from the original: `--interval-in-minutes`, `--report-metrics`,
`--success-metric`, `--silent` and the short flags `-s`, `-v`.

## Development

```sh
go test ./...

# also test against a real, empty Pushgateway
docker run --rm -d -p 9091:9091 prom/pushgateway:v1.11.4
PUSHGATEWAY_URL=http://localhost:9091 go test ./...
```
