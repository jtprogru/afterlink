// Package testcorpus задаёт общие контрольные запросы и тексты для проверки поиска PostgreSQL.
package testcorpus

import (
	"fmt"
	"strings"
)

var Cases = []struct{ Query, Section, Text string }{
	{`"свежесть данных"`, "Метрики", "Как измерить свежесть данных?"},
	{"сбои очереди", "Доставка", "Сбои при обработке очереди"},
	{"CI/CD", "Сборка", "Локальный CI/CD"},
	{"error_budget", "Alerts", "```\nerror_budget = 1\n```"},
	{`"disk pressure"`, "Capacity", "Avoid disk pressure"},
	{"HTTP 429", "Повторы", "Ответ HTTP со статусом 429"},
	{"C++", "Languages", "Modern C++"},
	{"откат версии", "Релизы", "Откат новой версии"},
	{"WAL checkpoint", "Журнал", "WAL mode: automatic checkpoint"},
	{`"read only"`, "Permissions", "Read only storage"},
	{"SIGTERM", "Shutdown", "Handle SIGTERM safely"},
	{"индекс GIN", "Поиск", "Индекс на базе GIN"},
	{"p95", "Latency", "Report p95 in milliseconds"},
	{`"часовой пояс"`, "Таймер", "Настроить часовой пояс"},
	{"резервная копия", "Архив", "Резервная локальная копия"},
	{"невстречающееся", "", ""}, {`"pressure disk"`, "", ""}, {"CI-CD", "", ""},
}

// Article возвращает название и тело Markdown для номера от 1 до размера корпуса.
func Article(i int) (title, body string) {
	title = fmt.Sprintf("Документ %d", i)
	body = strings.Repeat("Обычный текст. Local notes.\n\n", 1+i%100)
	if i%50 == 0 {
		body += "CI CD, error budget.\n\n"
	}
	if i <= len(Cases) && Cases[i-1].Section != "" {
		c := Cases[i-1]
		body += "## " + c.Section + "\n\n" + c.Text
	}
	return title, body
}
