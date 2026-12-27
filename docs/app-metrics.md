# App metrics

Any app can send its own metrics to j-mon with OpenTelemetry: request rates,
errors, latencies, queue lengths, whatever it measures. `docs/metrics.md`
covers server metrics, which come from the offsite agent (`j-mon-agent`) and are
stored separately.

## Sending

Run `j-mon serve` where the app can reach it, and point any OpenTelemetry SDK
or Collector at it over **OTLP/HTTP** (JSON or protobuf, gzip optional; not
gRPC):

    OTEL_SERVICE_NAME=checkout
    OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf
    OTEL_EXPORTER_OTLP_ENDPOINT=http://collector:8777
    OTEL_EXPORTER_OTLP_HEADERS=Authorization=Bearer <token>

- `service.name` is required and names the app. Set `service.instance.id` (or
  `host.id`) too if more than one copy runs: copies that can't be told apart
  write to the same series, and where their timestamps coincide only the first
  is kept.
- **A collector that is off loses app metrics.** Unlike `j-mon-agent`, SDKs
  retry for about a minute and then drop. Run `serve` all the time, or put an
  OpenTelemetry Collector with a persistent queue in between. Cumulative
  counters survive a gap as an average across it; delta ones, gauges and any
  restart inside the gap don't.
- `j-mon pull` does not carry app metrics. The offsite agent has no network
  code, so it can't receive them.

## Reading

    j-mon apps                     # every app, with its instances
    j-mon apps checkout            # its HTTP routes, and the metrics it sends
    j-mon metric queue.depth       # any metric, one line per set of labels
    j-mon metric orders -app checkout -window 24h

`apps` and `metric` look back `-window` (default 1h) and take `-remote` like
the other metrics commands. Over HTTP they are `GET /v1/sources` and
`GET /v1/series?metric=&source=&since=<epoch ms>`.

The route table comes from `http.server.request.duration`, or the older
`http.server.duration`, grouped by `http.request.method` and `http.route` over
all of an app's instances. Errors are 5xx responses, and requests with an
`error.type` and no status.

## What is stored

| OTLP type | Stored | Read as |
|---|---|---|
| gauge, and cumulative sum that isn't monotonic | value | last, min, average, max |
| monotonic sum, and any delta sum | value as sent | increase and rate |
| histogram with explicit buckets | count, sum, bucket counts | rate, mean, p50/p95/p99 |
| exponential histogram, summary | refused | |

Exponential histograms are refused because their buckets change scale from
point to point, and summaries because their quantiles can't be added up across
instances. SDKs send explicit buckets unless configured otherwise. A
histogram's min and max, exemplars, and resource attributes other than the
service, instance and host are not kept.

- **Refused points are always reported**, in OTLP's `partialSuccess` with a
  count and reasons, which SDKs log. The rest of the request is stored. This
  is gentler than for samples of a server, where one invalid sample fails the
  request, because a relayed request can carry many apps.
- **Which path a resource takes** is decided in `protocol.Split`. Anything
  from the `j-mon-agent` scope is host data. Otherwise a `service.name` makes
  it an app, even beside a `host.id`. A resource with only a `host.id`, such
  as an OpenTelemetry Collector's `hostmetrics`, fills the host tables with
  the metrics they have columns for, and the others become series under that
  host's name. No point is stored in both.
- **Labels** are turned into strings and sorted, so their order never matters.
- **Retries are safe**: a series holds one point per millisecond, and a
  second one is counted as a duplicate.

### Limits

| | |
|---|---|
| series per source (one instance of an app) | 2,000 |
| series in total | 50,000 |
| labels per series | 32, names to 128 bytes, values to 256 |
| histogram bounds | 256 |

At a series limit, known series go on being stored and new ones are refused.
Room is freed when retention removes a series' last point. Points over a label
limit are refused rather than cut, since cutting could merge two series.

## Rates

Counters are stored raw and rates worked out on read, as for servers:

- A new start time means a restart, so the new count is added whole. Each
  start time is followed separately, which keeps the numbers right when the
  old and new process overlap during a deploy.
- The first point in the window is a baseline, with one exception: if the app
  had already exported in the window without this series, the series is new and
  its first value counts. Otherwise an app's first ever 500 would never show.
- Rates are averages over the time the app was reporting in the window, the
  same for all of its series, so they add up. Growth that can't be measured,
  as from a single export, is a dash and not zero.
- Percentiles are estimated within a bucket. One past the last bound is shown
  as `>10s`. If instances use different buckets, there are none.

## Size and speed

Measured on a laptop with 20 hosts running one app each, every app with 20
request histograms (15 buckets) and 10 other series, exported once a minute:

| | 14 days (the default retention) | 90 days |
|---|---|---|
| points | 12.1 million | 77.8 million |
| file | 685 MB, 57 bytes a point | 4.4 GB, 56 bytes a point |
| list the apps | 3 ms | 4 ms |
| one app's routes, last hour | 2 ms | 3 ms |
| one app's routes, last day | 22 ms | 24 ms |
| one app's routes, 14 days | 0.3 s | 0.3 s |
| one app's routes, 90 days | | 3.6 s |
| every app's routes, last hour | 33 ms | 33 ms |
| every app's routes, last day | 0.5 s | 0.5 s |
| every app's routes, 14 days | 6.7 s | 7.3 s |
| every app's routes, 90 days | | 49 s |
| hourly retention sweep | 0.1 s | 0.1 s |

Read time depends on the window and not on how much is stored, so there are
**no rollups**: the default view takes milliseconds, and only a window of
weeks over every app at once is slow. `-remote` gives up after 15 seconds,
which such a window can reach; add `-app`, or shorten it. File size is the
real cost of a longer `-retention`, at about 2.4 MB a day per app of this
shape.

`TestSeriesScale` in `app/internal/storage` repeats the measurement.
