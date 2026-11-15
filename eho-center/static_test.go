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
