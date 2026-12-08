-- How a webhook wants its body: the full JSON message, or one line of
-- text for chat tools such as Slack.
ALTER TABLE webhooks ADD COLUMN format TEXT NOT NULL DEFAULT 'json' CHECK (format IN ('json', 'slack'));
