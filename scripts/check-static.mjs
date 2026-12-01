#!/usr/bin/env node
// Проверки фронтенда без внешних зависимостей:
//   1) escapeHtml экранирует HTML-метасимволы (XSS);
//   2) в шаблоны, присваиваемые innerHTML, не попадают неэкранированные данные.
//
// Запуск: node scripts/check-static.mjs eho-center/static/script.js eho-center-legacy/static/script.js

import fs from 'node:fs';

const files = process.argv.slice(2);
if (files.length === 0) {
  console.error('usage: node scripts/check-static.mjs <script.js> [...]');
  process.exit(2);
}

let failures = 0;

function fail(file, message) {
  failures++;
  console.error(`FAIL ${file}: ${message}`);
}

function extractEscapeHtml(source, file) {
  const match = source.match(/function\s+escapeHtml\s*\([^)]*\)\s*\{[\s\S]*?\n\}/);
  if (!match) {
    fail(file, 'escapeHtml() не найдена');
    return null;
  }
  try {
    return new Function(`${match[0]}; return escapeHtml;`)();
  } catch (error) {
    fail(file, `не удалось выполнить escapeHtml(): ${error.message}`);
    return null;
  }
}

function checkEscapeHtml(source, file) {
  const escapeHtml = extractEscapeHtml(source, file);
  if (!escapeHtml) return;

  const payload = '<img src=x onerror=alert(1)>';
  const escaped = escapeHtml(payload);
  if (escaped.includes('<') || escaped.includes('>')) {
    fail(file, `escapeHtml не экранирует потенциальный XSS: ${escaped}`);
  }
  if (!escaped.includes('&lt;img') || !escaped.includes('&gt;')) {
    fail(file, `escapeHtml возвращает неожиданный результат: ${escaped}`);
  }
  if (escapeHtml('"&') !== '&quot;&amp;' || escapeHtml("'") !== '&#39;') {
    fail(file, 'escapeHtml не экранирует кавычки/амперсанд');
  }
  if (escapeHtml(null) !== '' || escapeHtml(undefined) !== '') {
    fail(file, 'escapeHtml(null/undefined) должен возвращать пустую строку');
  }
}

function skipString(source, index) {
  const quote = source[index];
  if (quote === '`') return skipTemplate(source, index);

  let i = index + 1;
  while (i < source.length) {
    if (source[i] === '\\') {
      i += 2;
      continue;
    }
    if (source[i] === quote) return i + 1;
    i++;
  }
  throw new Error('unterminated string literal');
}

function skipTemplate(source, index) {
  let i = index + 1;
  while (i < source.length) {
    if (source[i] === '\\') {
      i += 2;
      continue;
    }
    if (source[i] === '`') return i + 1;
    if (source[i] === '$' && source[i + 1] === '{') {
      i = skipExpression(source, i + 2);
      continue;
    }
    i++;
  }
  throw new Error('unterminated template literal');
}

function skipExpression(source, index) {
  let depth = 1;
  let i = index;
  while (i < source.length) {
    const ch = source[i];
    if (ch === "'" || ch === '"' || ch === '`') {
      i = skipString(source, i);
      continue;
    }
    if (ch === '{') {
      depth++;
    } else if (ch === '}') {
      depth--;
      if (depth === 0) return i + 1;
    }
    i++;
  }
  throw new Error('unterminated template expression');
}

function readTemplate(source, index) {
  let i = index + 1;
  const expressions = [];
  while (i < source.length) {
    const ch = source[i];
    if (ch === '\\') {
      i += 2;
      continue;
    }
    if (ch === '`') return { expressions, end: i + 1 };
    if (ch === '$' && source[i + 1] === '{') {
      const expressionStart = i + 2;
      const expressionEnd = skipExpression(source, expressionStart);
      expressions.push(source.slice(expressionStart, expressionEnd - 1).trim());
      i = expressionEnd;
      continue;
    }
    i++;
  }
  throw new Error('unterminated template literal');
}

const SAFE_EXPRESSIONS = [
  /escapeHtml\s*\(/,
  /^encodeURIComponent\s*\(/,
  /^\([\s\S]*\?[\s\S]*escapeHtml\s*\(/, // тернарный оператор с экранированной вставкой
  /^[A-Z][A-Z0-9_]*$/, // константы вроде CHATS_PAGE_SIZE
  /^(count|offset|sizeText|html)$/,
  /\.length$/,
  /^\(\s*file\.size\s*\/\s*1024\s*\/\s*1024\s*\)\.toFixed\(1\)$/,
  /^\(\s*file\.size\s*\/\s*1024\s*\)\.toFixed\(1\)$/,
  /^statusMap\[/, // статическая карта статусов
  /\.includes\(/, // проверка значения по фиксированному списку
];

function isSafeExpression(expression) {
  return SAFE_EXPRESSIONS.some((pattern) => pattern.test(expression));
}

function checkInnerHTML(source, file) {
  checkTemplateAssignments(source, file, /\.innerHTML\s*=\s*/g, 'innerHTML');
  // HTML часто собирается в переменную html и затем присваивается innerHTML.
  checkTemplateAssignments(source, file, /\bhtml\s*\+?=\s*/g, 'html');
}

function checkTemplateAssignments(source, file, assignment, label) {
  let match;
  while ((match = assignment.exec(source)) !== null) {
    let index = assignment.lastIndex;
    while (index < source.length && /\s/.test(source[index])) index++;
    if (source[index] !== '`') continue; // строковые литералы и готовый html проверяются вручную

    let template;
    try {
      template = readTemplate(source, index);
    } catch (error) {
      fail(file, `не удалось разобрать ${label}: ${error.message}`);
      continue;
    }

    for (const expression of template.expressions) {
      if (!isSafeExpression(expression)) {
        const line = source.slice(0, index).split('\n').length;
        fail(file, `${label} (строка ${line}) интерполирует неэкранированное выражение: \${${expression}}`);
      }
    }
    assignment.lastIndex = template.end;
  }
}

for (const file of files) {
  let source;
  try {
    source = fs.readFileSync(file, 'utf8');
  } catch (error) {
    fail(file, `не удалось прочитать файл: ${error.message}`);
    continue;
  }
  checkEscapeHtml(source, file);
  checkInnerHTML(source, file);
}

if (failures > 0) {
  console.error(`\n${failures} проверок не прошло`);
  process.exit(1);
}

console.log(`OK: ${files.length} файл(а) прошли проверки escapeHtml и innerHTML`);
