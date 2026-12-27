-- The record of events (21-odin-build sections 2 and 7). A repeated message has the same id, at and type and is
-- merged away, so reads use FINAL. The events service sets the TTL again to odin.events.keep_days.
CREATE TABLE IF NOT EXISTS {odin}.event (
  id String, at DateTime64(3, 'UTC'), type LowCardinality(String), product LowCardinality(String),
  actor_kind LowCardinality(String), actor_id String, ids Array(String), data String, tenant String
) ENGINE = ReplacingMergeTree ORDER BY (toDate(at), type, id) TTL toDateTime(at) + INTERVAL 400 DAY;
