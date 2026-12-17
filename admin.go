package main

import (
	"fmt"
	"log"
	"strings"
	"time"

	maxbot "github.com/max-messenger/max-bot-api-client-go"
	"github.com/max-messenger/max-bot-api-client-go/schemes"
)


// ---------- Админы ----------

var adminIDs = map[int64]bool{
	382589186:     true, // ← замени на свой MAX ID (см. шаг 4)
	39453994: true, // ← замени на MAX ID второго админа
}

func isAdmin(userID int64) bool { return adminIDs[userID] }

const StateAdminBroadcast = "adm_broadcast"

// ---------- Меню админки ----------

func sendAdminMenu(chatID int64) {
	kb := maxbot.InlineKeyboard()
	kb.AddRow().
		AddCallback("📊 Статистика", schemes.POSITIVE, "adm_stats").
		AddCallback("👥 Пользователи", schemes.POSITIVE, "adm_users")
	kb.AddRow().AddCallback("📋 Последние объявления", schemes.POSITIVE, "adm_listings")
	kb.AddRow().AddCallback("📣 Рассылка всем", schemes.POSITIVE, "adm_broadcast")
	kb.AddRow().AddCallback("⬅️ В меню", schemes.DEFAULT, "back_to_menu")

	msg := maxbot.NewMessage().
		SetChat(chatID).
		SetText("🛠 Админ-панель ВИТОРГ\n\nВыбери раздел:").
		AddKeyboard(kb)
	api.Messages.Send(ctx, msg)
}

// ---------- Обработчики кнопок ----------

func handleAdminCallback(chatID, userID int64, payload string) {
	switch payload {

	case "adm_stats":
		var users, ads, published int
		db.QueryRow("SELECT COUNT(*) FROM users").Scan(&users)
		db.QueryRow("SELECT COUNT(*) FROM ads").Scan(&ads)
		db.QueryRow("SELECT COUNT(*) FROM ads WHERE status = 'published'").Scan(&published)
		sendText(chatID, fmt.Sprintf(
			"📊 Статистика\n\n👤 Пользователей: %d\n📦 Объявлений: %d\n✅ Опубликовано: %d\n\n🏙 Города пользователей:\n%s\n🕐 %s",
			users, ads, published, cityStatsText(), time.Now().Format("02.01.2006 15:04")))


	case "adm_users":
		rows, err := db.Query(`
			SELECT u.user_id, COALESCE(u.first_name,''), COALESCE(u.last_name,''),
			       COALESCE(p.city,''), COALESCE(p.region,'')
			FROM users u
			LEFT JOIN profiles p ON p.user_id = u.user_id
			ORDER BY u.user_id DESC LIMIT 10`)
		if err != nil {
			sendText(chatID, "❌ Ошибка запроса: "+err.Error())
			return
		}
		defer rows.Close()
		var b strings.Builder
		b.WriteString("👥 Последние 10 пользователей:\n\n")
		i := 0
		for rows.Next() {
			var id int64
			var fn, ln, city, region string
			if rows.Scan(&id, &fn, &ln, &city, &region) == nil {
				cityLine := "—"
				if city != "" {
					if region != "" && region != "-" {
						cityLine = city + " (" + region + ")"
					} else {
						cityLine = city
					}
				}
				b.WriteString(fmt.Sprintf("%d. %s %s · 🏙 %s (ID: %d)\n", i+1, fn, ln, cityLine, id))
				i++
			}
		}
		if i == 0 {
			b.WriteString("Пока пусто.")
		}
		sendText(chatID, b.String())



	case "adm_listings":
		rows, err := db.Query(`SELECT id, title, COALESCE(description,''), price, user_id, COALESCE(status,''),
			COALESCE(city,''), COALESCE(region,'')
			FROM ads ORDER BY created_at DESC LIMIT 10`)
		if err != nil {
			sendText(chatID, "❌ Ошибка запроса: "+err.Error())
			return
		}
		defer rows.Close()
		var b strings.Builder
		b.WriteString("📋 Последние 10 объявлений:\n\n")
		i := 0
		for rows.Next() {
			var id, userID, price int64
			var title, desc, status, city, region string
			if rows.Scan(&id, &title, &desc, &price, &userID, &status, &city, &region) == nil {
				statusIcon := "⛔"
				if status == "published" {
					statusIcon = "✅"
				}
				cityLine := ""
				if city != "" {
					if region != "" && region != "-" {
						cityLine = " · 🏙 " + city + " (" + region + ")"
					} else {
						cityLine = " · 🏙 " + city
					}
				}
				b.WriteString(fmt.Sprintf("%d. %s — %d ₽ %s%s (от ID: %d)\n", i+1, title, price, statusIcon, cityLine, userID))
				i++
			}
		}
		if i == 0 {
			b.WriteString("Объявлений пока нет.")
		}
		sendText(chatID, b.String())



	case "adm_broadcast":
		if err := setState(userID, StateAdminBroadcast); err != nil {
			log.Printf("❌ Ошибка установки состояния: %v", err)
			return
		}
		sendText(chatID, "📣 Рассылка всем пользователям\n\nНапиши текст сообщения одним сообщением. Для отмены отправь /cancel")
	}
}

// ---------- Рассылка ----------

func handleAdminBroadcastText(chatID, userID int64, text string) {
	if strings.TrimSpace(text) == "/cancel" {
		_ = clearState(userID)
		sendAdminMenu(chatID)
		return
	}

	rows, err := db.Query("SELECT chat_id FROM users")
	if err != nil {
		sendText(chatID, "❌ Не удалось получить список пользователей.")
		return
	}
	defer rows.Close()

	sent, failed := 0, 0
	for rows.Next() {
		var cid int64
		if rows.Scan(&cid) != nil {
			continue
		}
		if err := api.Messages.Send(ctx,
			maxbot.NewMessage().SetChat(cid).SetText("📣 Рассылка от ВИТОРГ:\n\n"+text),
		); err != nil {
			failed++
		} else {
			sent++
		}
		time.Sleep(50 * time.Millisecond) // мягкий темп, чтобы не упереться в лимиты
	}

	_ = clearState(userID)
	sendText(chatID, fmt.Sprintf("✅ Рассылка отправлена: %d получено, %d ошибок.", sent, failed))
}

// ---------- Города ----------

func cityStatsText() string {
	rows, err := db.Query(`
		SELECT COALESCE(NULLIF(city, ''), 'Не указан') AS city,
		       COALESCE(NULLIF(region, ''), '') AS region,
		       COUNT(*)
		FROM profiles
		GROUP BY city, region
		ORDER BY COUNT(*) DESC
		LIMIT 10`)
	if err != nil {
		log.Printf("❌ Ошибка статистики по городам: %v", err)
		return ""
	}
	defer rows.Close()

	var b strings.Builder
	for rows.Next() {
		var city, region string
		var n int
		if rows.Scan(&city, &region, &n) == nil {
			if region != "" && region != "-" {
				fmt.Fprintf(&b, "🏙 %s (%s) — %d\n", city, region, n)
			} else {
				fmt.Fprintf(&b, "🏙 %s — %d\n", city, n)
			}
		}
	}
	return b.String()
}

