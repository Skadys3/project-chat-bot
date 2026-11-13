#!/bin/bash
echo "🛑 Остановка сервера..."
fuser -k 3000/tcp >/dev/null 2>&1

if [ $? -eq 0 ]; then
    echo "✅ Сервер успешно остановлен."
else
    echo "ℹ️ Сервер не был запущен."
fi
sleep 2
