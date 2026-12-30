# У старого образа некоторых счётчиков может не быть. Это не нули.
function n(key) { return key in counts ? counts[key] : "—" }

{
    for (i = 1; i <= NF; i++) {
        split($i, field, "=")
        counts[field[1]] = field[2]
    }
}

END {
    print "\nБиблиотека и очередь:"
    print "  • Статей: " n("articles") ", требуют проверки: " n("needs_check")
    print "  • Снимков: " n("snapshots") ", файлов в архиве: " n("artifacts")
    print "  • Партий: " n("batches") ", включённых расписаний: " n("schedules")
    print "  • Заданий: " n("jobs") ", попыток: " n("attempts")
    print "    В очереди: " n("queued") ", в работе: " n("running") ", ждут повтора: " n("retry_wait")
    print "    Завершено успешно: " n("succeeded") ", с ошибкой: " n("failed") ", отменено: " n("cancelled")
    print "  • Событий для индексации: " n("outbox_pending") ", из них на повтор: " n("outbox_retry")
    print "  • Подписок: " n("feeds") ", активных: " n("feeds_active") ", на паузе: " n("feeds_paused") ", в архиве: " n("feeds_retired")
    print "    Ждут первой проверки: " n("feeds_priming") ", опрос заблокирован: " n("feeds_blocked")
    print "  • Находок: " n("discoveries") ", новых: " n("discoveries_new") ", пропущено: " n("discoveries_skipped") ", в библиотеке: " n("discoveries_saved")
}
