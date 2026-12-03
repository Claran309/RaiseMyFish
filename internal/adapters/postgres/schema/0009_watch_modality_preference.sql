-- 每路仅记录主人明确选择的开关，升级后从空表沿用启动配置。
CREATE TABLE watch_modality_preference (
    modality TEXT PRIMARY KEY CHECK (modality IN ('video', 'audio')),
    enabled BOOLEAN NOT NULL
);
