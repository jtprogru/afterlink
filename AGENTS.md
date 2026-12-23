# Фронтенд Afterlink

Перед изменениями HTML, CSS или клиентского JavaScript используй [Modern Web Guidance](https://github.com/GoogleChrome/modern-web-guidance/tree/main/skills/modern-web-guidance). Найди рекомендации по конкретному UI-паттерну, прочитай подходящие руководства и сверь с ними результат. Например:

```sh
DISABLE_TELEMETRY=1 npx -y modern-web-guidance@latest search "align responsive list rows"
DISABLE_TELEMETRY=1 npx -y modern-web-guidance@latest retrieve "css-layout,typography"
```

Если CLI недоступен, читай соответствующие файлы в `skills/modern-web-guidance/guides/` репозитория по ссылке. Не передавай в поиск данные пользователей или код проекта.

Сохраняй работу без JavaScript и используй существующие стили Afterlink. В Playwright проверяй изменённый экран в узком и широком окне, с длинным текстом и в обеих темах. Для `data-live` проверяй сохранение фокуса и раскрытых секций после обновления.
