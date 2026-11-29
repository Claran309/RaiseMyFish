ALTER TABLE reply_opportunity
    ADD COLUMN kind TEXT NOT NULL DEFAULT '',
    ADD COLUMN observation_id TEXT NOT NULL DEFAULT '';
