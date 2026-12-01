//go:build ignore

package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

func main() {
	inputDir := "icons"
	outputFile := "sprite.svg"

	fmt.Println("🎨 Начинаем сборку SVG-спрайта...")

	// 1. Проверяем, существует ли папка icons
	if _, err := os.Stat(inputDir); os.IsNotExist(err) {
		log.Fatalf("❌ Папка '%s' не найдена. Создайте её и положите туда SVG файлы.", inputDir)
	}

	files, err := os.ReadDir(inputDir)
	if err != nil {
		log.Fatalf("❌ Не удалось прочитать папку %s: %v", inputDir, err)
	}

	var spriteBuilder strings.Builder
	spriteBuilder.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" style="display: none;">` + "\n")

	count := 0
	// Регулярные выражения для очистки
	reViewBox := regexp.MustCompile(`viewBox="([^"]+)"`)
	reInner := regexp.MustCompile(`(?s)<svg[^>]*>(.*)</svg>`)
	reComment := regexp.MustCompile(`<!--.*?-->`)
	reFill := regexp.MustCompile(`fill="#[0-9a-fA-F]{3,6}"`)
	reStroke := regexp.MustCompile(`stroke="#[0-9a-fA-F]{3,6}"`)

	for _, file := range files {
		if filepath.Ext(file.Name()) != ".svg" {
			continue
		}

		filePath := filepath.Join(inputDir, file.Name())
		content, err := os.ReadFile(filePath)
		if err != nil {
			log.Printf("⚠️ Ошибка чтения %s: %v", file.Name(), err)
			continue
		}

		svgContent := string(content)
		id := "icon-" + strings.TrimSuffix(file.Name(), ".svg")

		// Извлекаем viewBox (если его нет, ставим дефолт 24x24)
		viewBox := "0 0 24 24"
		if match := reViewBox.FindStringSubmatch(svgContent); len(match) > 1 {
			viewBox = match[1]
		}

		// Извлекаем внутренности (всё, что между <svg> и </svg>)
		innerContent := ""
		if match := reInner.FindStringSubmatch(svgContent); len(match) > 1 {
			innerContent = match[1]
		} else {
			log.Printf("⚠️ Не удалось найти теги <svg> в %s", file.Name())
			continue
		}

		// Очистка:
		innerContent = reComment.ReplaceAllString(innerContent, "")                     // Удаляем комментарии Inkscape
		innerContent = reFill.ReplaceAllString(innerContent, `fill="currentColor"`)     // Красим заливку
		innerContent = reStroke.ReplaceAllString(innerContent, `stroke="currentColor"`) // Красим обводку
		innerContent = strings.TrimSpace(innerContent)

		// Собираем тег <symbol>
		spriteBuilder.WriteString(fmt.Sprintf(`  <symbol id="%s" viewBox="%s">`+"\n    %s\n  </symbol>\n", id, viewBox, innerContent))
		count++
	}

	spriteBuilder.WriteString(`</svg>`)

	// Сохраняем файл
	err = os.WriteFile(outputFile, []byte(spriteBuilder.String()), 0644)
	if err != nil {
		log.Fatalf("❌ Ошибка записи %s: %v", outputFile, err)
	}

	fmt.Printf("✅ Готово! Собрано %d иконок. Файл '%s' создан.\n", count, outputFile)
	fmt.Println("👉 Скопируй содержимое файла sprite.svg в index.html (в самое начало body)")
}
