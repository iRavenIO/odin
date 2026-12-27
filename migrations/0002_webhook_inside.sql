-- Whether a webhook may reach a private address: only when whoever wrote the address may change settings.
ALTER TABLE odin_webhook ADD COLUMN may_reach_inside INTEGER NOT NULL DEFAULT 0;
