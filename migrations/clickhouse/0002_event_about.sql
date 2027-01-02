-- What an event is about in general words, and the run that caused it. about and cause are the parts of the message as they came,
-- empty for an event without them. The others are the members that the record can be asked by.
ALTER TABLE {odin}.event
  ADD COLUMN IF NOT EXISTS about_source LowCardinality(String), ADD COLUMN IF NOT EXISTS about_place String,
  ADD COLUMN IF NOT EXISTS about_kind LowCardinality(String), ADD COLUMN IF NOT EXISTS cause_run String,
  ADD COLUMN IF NOT EXISTS about String, ADD COLUMN IF NOT EXISTS cause String;
