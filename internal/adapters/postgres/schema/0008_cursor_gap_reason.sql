-- 0008_cursor_gap_reason.sql
-- 为采集水位表补充持久化的缺口原因字段，便于平台无法向历史补齐时在面板长期可见与追溯。

ALTER TABLE channel_cursor
    ADD COLUMN IF NOT EXISTS gap_reason TEXT NOT NULL DEFAULT '';
