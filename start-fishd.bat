@echo off
cd /d %~dp0
if not exist config\fishd.toml (
  echo 缺少 config\fishd.toml，请从 config\fishd.example.toml 复制并填写。
  exit /b 1
)
go run .\cmd\fishd -config config\fishd.toml run
