package main

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// assetRef ловит ссылки на встроенные файлы в HTML: src="/static/..." и
// href="/static/...". Якоря (?query, #fragment) отбрасываются.
var assetRef = regexp.MustCompile(`(?:src|href)="(/static/[^"#?]+)`)

// TestEmbeddedPagesReferenceExistingAssets страхует от переименования или
// удаления статики, на которую ссылаются страницы: без этого битая ссылка
// обнаруживается только в браузере после деплоя.
func TestEmbeddedPagesReferenceExistingAssets(t *testing.T) {
	for _, page := range []string{"static/index.html", "static/index1.html"} {
		data, err := staticFiles.ReadFile(page)
		require.NoError(t, err, "страница %s должна быть во встроенной статике", page)

		refs := assetRef.FindAllStringSubmatch(string(data), -1)
		require.NotEmpty(t, refs, "в %s не найдено ни одной ссылки на /static/", page)

		for _, ref := range refs {
			asset := strings.TrimPrefix(ref[1], "/")
			_, err := fs.Stat(staticFiles, asset)
			assert.NoError(t, err, "%s ссылается на отсутствующий файл %s", page, ref[1])
		}
	}
}

// TestPagesDeclareViewport страхует от потери meta viewport: без неё
// интерфейс на телефоне рендерится в десктопном масштабе.
func TestPagesDeclareViewport(t *testing.T) {
	for _, page := range []string{"static/index.html", "static/index1.html"} {
		data, err := staticFiles.ReadFile(page)
		require.NoError(t, err)
		assert.Contains(t, string(data), `name="viewport"`, "%s должен объявлять viewport", page)
	}
}

func TestFrontendUsesSharedAPIAndExternalStyles(t *testing.T) {
	for _, page := range []string{"static/index.html", "static/index1.html"} {
		data, err := staticFiles.ReadFile(page)
		require.NoError(t, err)
		assert.NotContains(t, string(data), "style=", "%s must not contain inline style attributes", page)
		assert.NotContains(t, string(data), "<style", "%s must load styles from the stylesheet", page)
	}
	apiClient, err := staticFiles.ReadFile("static/api.js")
	require.NoError(t, err)
	assert.Contains(t, string(apiClient), "csrf_invalid", "shared API client must refresh CSRF token and retry")
	assert.Contains(t, string(apiClient), "window.location.assign('/login')", "unauthorized API calls must redirect to login")
	script, err := staticFiles.ReadFile("static/script.js")
	require.NoError(t, err)
	assert.NotContains(t, string(script), "style=", "script templates must not add inline style attributes")
	assert.Contains(t, string(script), "rel=\"noopener noreferrer\"", "external MAX links must isolate the opened tab")
	assert.Contains(t, string(script), "getDefaultDelay()", "message delays must preserve a valid zero value")
	assert.Contains(t, string(script), "loadNextChatPage", "chat results must support pagination")
}

func TestDefaultBroadcastDelayIs250ms(t *testing.T) {
	script, err := staticFiles.ReadFile("static/script.js")
	require.NoError(t, err)
	text := string(script)
	assert.Contains(t, text, "return 250;", "пустая или некорректная настройка должна давать 250 мс")
	assert.Contains(t, text, "? value : 250;", "некорректное сохранённое значение должно давать 250 мс")
	assert.Contains(t, text, "1000 / delay", "оценка времени должна учитывать паузу между сообщениями")

	page, err := staticFiles.ReadFile("static/index.html")
	require.NoError(t, err)
	assert.Contains(t, string(page), `id="settingsDefaultDelay" value="250"`, "поле паузы должно по умолчанию показывать 250 мс")
	assert.Contains(t, string(page), "Пауза между сообщениями одной рассылки (мс)", "подпись должна называть паузу одной рассылки")
}

// TestScriptConfirmsSendAndClearsDraftOnLogout проверяет требования к
// фронтенду, которые легко потерять при рефакторинге script.js.
func TestScriptConfirmsSendAndClearsDraftOnLogout(t *testing.T) {
	data, err := staticFiles.ReadFile("static/script.js")
	require.NoError(t, err)
	script := string(data)

	assert.Contains(t, script, "чатов? «", "перед отправкой должно быть подтверждение с числом чатов и началом текста")
	assert.Contains(t, script, "Вложений: ${uploadedFiles.length}", "в подтверждении должно быть число вложений")
	assert.Contains(t, script, "localStorage.removeItem('draftText')", "черновик должен удаляться при выходе")
	assert.Contains(t, script, "localStorage.removeItem('uploadedFiles')", "список файлов должен удаляться при выходе")
	assert.Contains(t, script, "sendButton.disabled = true", "кнопка отправки должна блокироваться на время запроса")
}
