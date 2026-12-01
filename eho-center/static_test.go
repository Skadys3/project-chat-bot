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
