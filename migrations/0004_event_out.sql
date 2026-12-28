-- The events that the queue has not taken yet, each written with the change that it tells of. message is the whole
-- message. They are sent in the order of seq, and a row goes when the queue has its message.
-- Until held_until neither the row nor a later one is sent: whoever made the change is still putting it into effect.
CREATE TABLE odin_event_out (
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  id TEXT NOT NULL UNIQUE,
  tenant_id TEXT NOT NULL,
  message TEXT NOT NULL,
  held_until INTEGER NOT NULL,
  created_at INTEGER NOT NULL
) STRICT;
