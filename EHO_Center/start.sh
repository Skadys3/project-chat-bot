#!/bin/bash
if fuser 3000/tcp >/dev/null 2>&1; then
    echo "⚠️ Сервер уже запущен! Сначала остановите его."
    sleep 3
    exit 1
fi

cd ~/projects/EHO_Center
echo "🚀 Запуск сервера ЭХО Центра..."
go run -tags "json1" main.go
