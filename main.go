package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"html"
	"log"
	"net/http"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"time"
	"sort"

	_ "github.com/mattn/go-sqlite3"
	maxbot "github.com/max-messenger/max-bot-api-client-go"
	"github.com/max-messenger/max-bot-api-client-go/schemes"
)

var (
	api *maxbot.Api
	db  *sql.DB
	ctx = context.Background()
)






var (
	geoDB     *sql.DB
	cityNames = make(map[string]string) // "мариинск" -> "Мариинск"
)


type GeoCity struct {
	ID      int64
	Name    string
	Region  string
	Important int64
}

var (
	citiesByID  = make(map[int64]GeoCity)     // id -> город
	citiesByKey = make(map[string][]int64)    // "мариинск" -> [id, ...]
)





// откуда пользователь открыл просмотр объявления
var viewContext = make(map[int64]string) // userID -> "ads" | "search" | "favorites"

// последний поисковый запрос — чтобы вернуть пользователя к тем же результатам
var lastSearch = make(map[int64]string) // userID -> query


// editAdTargets — какое объявление редактируем (userID -> adID)
var editAdTargets = make(map[int64]int64)

// Ad — одно объявление пользователя
type Ad struct {
	ID     int64
	UserID int64
	Title  string
	Desc   string
	Price  int64
	Status string
	Views  int64
	Photos []string
	City   string
	Region string
}


// состояния пользователя
const (
	StateNone             = "none"
	StateAwaitAdTitle     = "await_ad_title"
	StateAwaitAdDesc      = "await_ad_desc"
	StateAwaitAdPhoto     = "await_ad_photo"
	StateAwaitAdPrice     = "await_ad_price"
	StateEditAdTitle      = "edit_ad_title"
	StateEditAdDesc       = "edit_ad_desc"
	StateEditAdPrice      = "edit_ad_price"
	StateAwaitSearchQuery = "await_search_query"
	StateAwaitCity = "awaiting_city"
	StateAwaitAdCity = "await_ad_city"

)

// временное хранение черновика объявления (в памяти; для прода лучше в БД)
var adDrafts = make(map[int64]*AdDraft)

type AdDraft struct {
	UserID int64
	Title  string
	Desc   string
	Photos []string
	Price  int64
	City   string
	Region string
}


// ---------- Хелперы состояний ----------
func setState(userID int64, state string) error {
	_, err := db.Exec(`INSERT INTO states (user_id, state) VALUES (?, ?)
		ON CONFLICT(user_id) DO UPDATE SET state = excluded.state`, userID, state)
	return err
}

func getState(userID int64) (string, error) {
	var s string
	err := db.QueryRow(`SELECT state FROM states WHERE user_id = ?`, userID).Scan(&s)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return s, err
}

func clearState(userID int64) error {
	_, err := db.Exec(`DELETE FROM states WHERE user_id = ?`, userID)
	return err
}

// ---------- Отправка текста ----------
func sendText(chatID int64, text string) {
	if err := api.Messages.Send(ctx,
		maxbot.NewMessage().
			SetChat(chatID).
			SetText(text),
	); err != nil {
		log.Printf("❌ Ошибка отправки: %v", err)
	}
}

// ---------- Отправка фото по токену ----------
func sendPhotoByToken(chatID int64, token string) error {
	msg := maxbot.NewMessage().
		SetChat(chatID).
		AddPhoto(&schemes.PhotoTokens{
			Photos: map[string]schemes.PhotoToken{
				"0": {Token: token},
			},
		})
	return api.Messages.Send(ctx, msg)
}

// ---------- Проверки пользователей ----------
func userExists(userID int64) (bool, error) {
	var count int
	err := db.QueryRow("SELECT COUNT(*) FROM users WHERE user_id = ?", userID).Scan(&count)
	return count > 0, err
}

func userExistsByChat(chatID int64) (bool, error) {
	var count int
	err := db.QueryRow("SELECT COUNT(*) FROM users WHERE chat_id = ?", chatID).Scan(&count)
	return count > 0, err
}

func registerUser(userID, chatID int64, firstName, lastName string) error {
	_, err := db.Exec(`INSERT INTO users (user_id, chat_id, first_name, last_name)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET chat_id = excluded.chat_id,
			first_name = excluded.first_name, last_name = excluded.last_name`,
		userID, chatID, firstName, lastName)
	return err
}

// ---------- Приветствие и меню ----------
func sendWelcome(chatID int64, name string) {
	safeName := html.EscapeString(strings.TrimSpace(name))
	text := fmt.Sprintf(
		"<em><b>%s</b></em> 👋 Добро пожаловать в <b>ВИТОРГ</b>!\n\n"+
			"Здесь ты можешь:\n• 🛒 Купить\n• 💰 Продать\n\n"+
			"⚡ Всё просто:\n1. Создаёшь анкету\n2. Выбираешь действие\n3. Находишь предложения или размещаешь своё\n\n"+
			"🤝 Общайся напрямую без посредников\n\n"+
			"🚀 Начни сейчас — это займёт меньше минуты",
		safeName,
	)

	kb := api.Messages.NewKeyboardBuilder()
	kb.AddRow().AddCallback("Создать анкету", schemes.POSITIVE, "start_profile")
	
		kb.AddRow().AddLink("🚗 Тест-драйв ВИТОРГ — вопросы и баги", schemes.DEFAULT,
		"https://max.ru/join/OGS9GOGEpbfmD_lwhzNkPv2WICpCp9tOYSyc--U8Bs0")


	msg := maxbot.NewMessage().
		SetChat(chatID).
		SetText(text).
		SetFormat("html").
		AddKeyboard(kb)

	photo, err := api.Uploads.UploadPhotoFromFile(ctx, "1.jpeg")
	if err == nil {
		msg.AddPhoto(photo)
	} else {
		log.Println("Фото не загрузилось, отправляю без него:", err)
	}

	if err := api.Messages.Send(ctx, msg); err != nil {
		log.Printf("❌ Ошибка отправки приветствия: %v", err)
	}
}

// Главное меню
func MainMenu(chatID int64) {
	msg := maxbot.NewMessage().
		SetChat(chatID).
		SetText("📋 Главное меню — выбери раздел:").
		AddKeyboard(BuildNavKeyboard())

	if err := api.Messages.Send(ctx, msg); err != nil {
		log.Printf("❌ Ошибка отправки меню: %v", err)
	}
}

// BuildNavKeyboard — только собирает и возвращает клавиатуру
func BuildNavKeyboard() *maxbot.Keyboard {
	kb := maxbot.InlineKeyboard()

	kb.AddRow().
		AddCallback("🔍 Поиск", schemes.POSITIVE, "nav_search").
		AddCallback("❤️ Избранное", schemes.POSITIVE, "nav_favorites")
	kb.AddRow().
		AddCallback("📦 Объявления", schemes.POSITIVE, "nav_ads").
		AddCallback("💬 Сообщения", schemes.POSITIVE, "nav_messages")
	kb.AddRow().AddCallback("👤 Профиль", schemes.POSITIVE, "show_profile")
	
		kb.AddRow().AddLink("🚗 Тест-драйв (вопросы и баги)", schemes.DEFAULT,
		"https://max.ru/join/OGS9GOGEpbfmD_lwhzNkPv2WICpCp9tOYSyc--U8Bs0")


	return kb
}

// sendProfileMenu отправляет анкету с кнопками «Изменить» и «Назад»
func sendProfileMenu(chatID int64, userID int64) {
	text, err := GetUserProfile(userID)
	if err != nil {
		log.Printf("❌ Ошибка чтения профиля: %v", err)
		sendText(chatID, "❌ Не удалось прочитать анкету. Попробуй позже.")
		return
	}

	msg := maxbot.NewMessage().
		SetChat(chatID).
		SetText(text).
		AddKeyboard(BuildProfileKeyboard())

	if err := api.Messages.Send(ctx, msg); err != nil {
		log.Printf("❌ Ошибка отправки анкеты: %v", err)
	}
}

func BuildProfileKeyboard() *maxbot.Keyboard {
	kb := maxbot.InlineKeyboard()
	kb.AddRow().AddCallback("📝 Изменить", schemes.POSITIVE, "start_profile")
	kb.AddRow().AddCallback("⬅️ Назад", schemes.POSITIVE, "back_to_menu")
	return kb
}

// ---------- Объявления ----------
func SendAdsList(chatID int64, userID int64) {
	ads, err := getUserAds(userID)
	if err != nil {
		log.Printf("❌ Ошибка чтения объявлений: %v", err)
		sendText(chatID, "⚠️ Не удалось загрузить список объявлений. Попробуй позже.")
		return
	}

	if len(ads) == 0 {
		kb := maxbot.InlineKeyboard()
		kb.AddRow().AddCallback("➕ Создать объявление", schemes.POSITIVE, "start_create_ad")
		kb.AddRow().AddCallback("⬅️ Назад в меню", schemes.DEFAULT, "back_to_menu")

		msg := maxbot.NewMessage().
			SetChat(chatID).
			SetText("📦 У тебя пока нет объявлений.\n\nХочешь создать первое?").
			AddKeyboard(kb)
		api.Messages.Send(ctx, msg)
		return
	}


viewContext[userID] = "ads"




	for _, a := range ads {
		// 1. Первое фото
		if len(a.Photos) > 0 {
			if err := sendPhotoByToken(chatID, a.Photos[0]); err != nil {
				log.Printf("❌ Ошибка отправки фото: %v", err)
			}
		}

		// 2. Текст объявления (описание подрезаем до 100 символов)
		desc := a.Desc
		if strings.TrimSpace(desc) == "" {
			desc = "(описание не указано)"
		}
		if runes := []rune(desc); len(runes) > 100 {
			desc = string(runes[:100]) + "…"
		}

		statusText := "⛔ Черновик"
		publishLabel := "📢 Опубликовать"
		if a.Status == "published" {
			statusText = "✅ Опубликовано"
			publishLabel = "🚫 Снять с публикации"
		}

		text := fmt.Sprintf(
			"📦 %s\n💰 %d ₽\n%s📝 %s\n👁 %d · ❤️ %d\n%s",
			a.Title, a.Price, adCityLine(a.City, a.Region), desc, a.Views, favoriteCount(a.ID), statusText,
		)


		// 3. Клавиатура объявления
		kb := maxbot.InlineKeyboard()
		kb.AddRow().AddCallback("👁 Открыть", schemes.DEFAULT, fmt.Sprintf("view_ad_%d", a.ID))
		kb.AddRow().AddCallback("✏️ Редактировать", schemes.DEFAULT, fmt.Sprintf("ad_edit_%d", a.ID))
		kb.AddRow().AddCallback(publishLabel, schemes.POSITIVE, fmt.Sprintf("ad_publish_%d", a.ID))
		kb.AddRow().AddCallback("🗑 Удалить", schemes.NEGATIVE, fmt.Sprintf("ad_delete_%d", a.ID))

		msg := maxbot.NewMessage().
			SetChat(chatID).
			SetText(text).
			AddKeyboard(kb)
		api.Messages.Send(ctx, msg)
	}

	// 4. Кнопки под списком
	kb := maxbot.InlineKeyboard()
	kb.AddRow().AddCallback("➕ Создать объявление", schemes.POSITIVE, "start_create_ad")
	kb.AddRow().AddCallback("⬅️ Назад в меню", schemes.DEFAULT, "back_to_menu")

	msg := maxbot.NewMessage().
		SetChat(chatID).
		SetText("Что хочешь сделать?").
		AddKeyboard(kb)
	api.Messages.Send(ctx, msg)
}

// сохранить объявление
func saveAdAndFinish(chatID int64, userID int64, d *AdDraft) {
	photosJSON, _ := json.Marshal(d.Photos)

	_, err := db.Exec(
		"INSERT INTO ads (user_id, title, description, photo_file_id, photos, price, city, region, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, datetime('now'))",
		userID, d.Title, d.Desc, d.Photos[0], string(photosJSON), d.Price, d.City, d.Region,
	)
	if err != nil {
		log.Printf("❌ Ошибка сохранения объявления: %v", err)
		sendText(chatID, "❌ Не удалось сохранить объявление. Попробуй позже.")
		return
	}

	cityLine := ""
	if d.City != "" {
		cityLine = "🏙 Город: " + d.City
		if d.Region != "" && d.Region != "-" {
			cityLine += " (" + d.Region + ")"
		}
		cityLine += "\n"
	}

	sendText(chatID, fmt.Sprintf(
		"✅ Объявление создано!\n\n📦 %s\n💰 %d ₽\n%s\n%s",
		d.Title, d.Price, cityLine, d.Desc,
	))
	MainMenu(chatID)
}


// adCityLine — «🏙 Город (регион)» с переводом строки; пустая строка, если города нет
func adCityLine(city, region string) string {
	if city == "" {
		return ""
	}
	if region != "" && region != "-" {
		return "🏙 " + city + " (" + region + ")\n"
	}
	return "🏙 " + city + "\n"
}






// getUserAds возвращает объявления пользователя из базы
func getUserAds(userID int64) ([]Ad, error) {
	rows, err := db.Query(
		"SELECT id, title, COALESCE(description, ''), price, status, COALESCE(views, 0), COALESCE(photos, ''), COALESCE(city, ''), COALESCE(region, '') FROM ads WHERE user_id = ? ORDER BY created_at DESC",
		userID,
	)

	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var ads []Ad
	for rows.Next() {
		var a Ad
		var photosJSON string
		if err := rows.Scan(&a.ID, &a.Title, &a.Desc, &a.Price, &a.Status, &a.Views, &photosJSON, &a.City, &a.Region); err != nil {
			return nil, err
		}
		if photosJSON != "" {
			_ = json.Unmarshal([]byte(photosJSON), &a.Photos)
		}
		ads = append(ads, a)
	}
	return ads, rows.Err()
}

// getAdByID — одно объявление со всеми полями
func getAdByID(adID int64) (*Ad, error) {
	var a Ad
	var photosJSON string
	err := db.QueryRow(
		"SELECT id, user_id, title, COALESCE(description, ''), price, COALESCE(views, 0), COALESCE(photos, ''), status, COALESCE(city, ''), COALESCE(region, '') FROM ads WHERE id = ?", adID,
	).Scan(&a.ID, &a.UserID, &a.Title, &a.Desc, &a.Price, &a.Views, &photosJSON, &a.Status, &a.City, &a.Region)

	if err != nil {
		return nil, err
	}
	if photosJSON != "" {
		_ = json.Unmarshal([]byte(photosJSON), &a.Photos)
	}
	return &a, nil
}

// favoriteCount — сколько человек добавили объявление в избранное
func favoriteCount(adID int64) int {
	var n int
	db.QueryRow("SELECT COUNT(*) FROM ad_favorites WHERE ad_id = ?", adID).Scan(&n)
	return n
}

// ---------- Поиск ----------
// searchPublishedAds ищет по опубликованным объявлениям ДРУГИХ пользователей
// (название + описание, без учёта регистра), максимум 20 результатов
func searchPublishedAds(query string, excludeUserID int64) ([]Ad, error) {
	rows, err := db.Query(
		"SELECT id, user_id, title, COALESCE(description, ''), price, COALESCE(views, 0), COALESCE(photos, ''), COALESCE(city, ''), COALESCE(region, '') FROM ads WHERE status = 'published' AND user_id != ? ORDER BY created_at DESC LIMIT 200",
		excludeUserID,
	)

	if err != nil {
		return nil, err
	}
	defer rows.Close()

	q := strings.ToLower(strings.TrimSpace(query))

	var ads []Ad
	for rows.Next() {
		var a Ad
		var photosJSON string
		if err := rows.Scan(&a.ID, &a.UserID, &a.Title, &a.Desc, &a.Price, &a.Views, &photosJSON, &a.City, &a.Region); err != nil {

			return nil, err
		}
		if photosJSON != "" {
			_ = json.Unmarshal([]byte(photosJSON), &a.Photos)
		}
		if strings.Contains(strings.ToLower(a.Title+" "+a.Desc), q) {
			ads = append(ads, a)
		}
		if len(ads) >= 20 {
			break
		}
	}
	return ads, rows.Err()
}

// SendSearchResults — карточки найденных объявлений
func SendSearchResults(chatID int64, userID int64, query string, ads []Ad) {

viewContext[userID] = "search"
lastSearch[userID] = query


	if len(ads) == 0 {
		kb := maxbot.InlineKeyboard()
		kb.AddRow().AddCallback("🔍 Искать ещё", schemes.DEFAULT, "nav_search")
		kb.AddRow().AddCallback("⬅️ Назад в меню", schemes.DEFAULT, "back_to_menu")

		msg := maxbot.NewMessage().
			SetChat(chatID).
			SetText(fmt.Sprintf("🔍 По запросу «%s» ничего не нашлось.", query)).
			AddKeyboard(kb)
		api.Messages.Send(ctx, msg)
		return
	}

	sendText(chatID, fmt.Sprintf("🔍 Нашлось: %d шт.", len(ads)))

	for _, a := range ads {
		if len(a.Photos) > 0 {
			if err := sendPhotoByToken(chatID, a.Photos[0]); err != nil {
				log.Printf("❌ Ошибка отправки фото: %v", err)
			}
		}

		desc := a.Desc
		if strings.TrimSpace(desc) == "" {
			desc = "(описание не указано)"
		}
		if runes := []rune(desc); len(runes) > 100 {
			desc = string(runes[:100]) + "…"
		}

		text := fmt.Sprintf(
			"📦 %s\n💰 %d ₽\n%s📝 %s",
			a.Title, a.Price, adCityLine(a.City, a.Region), desc,
		)



		kb := maxbot.InlineKeyboard()
		kb.AddRow().AddCallback("👁 Открыть", schemes.POSITIVE, fmt.Sprintf("view_ad_%d", a.ID))

		msg := maxbot.NewMessage().
			SetChat(chatID).
			SetText(text).
			AddKeyboard(kb)
		api.Messages.Send(ctx, msg)
	}

	kb := maxbot.InlineKeyboard()
	kb.AddRow().AddCallback("🔍 Искать ещё", schemes.DEFAULT, "nav_search")
	kb.AddRow().AddCallback("⬅️ Назад в меню", schemes.DEFAULT, "back_to_menu")

	msg := maxbot.NewMessage().
		SetChat(chatID).
		SetText("Что дальше?").
		AddKeyboard(kb)
	api.Messages.Send(ctx, msg)
}

// ---------- Избранное ----------
func SendFavoritesList(chatID int64, userID int64) {

	viewContext[userID] = "favorites"


	rows, err := db.Query(`
		SELECT a.id, a.user_id, a.title, COALESCE(a.description, ''), a.price,
		       COALESCE(a.views, 0), COALESCE(a.photos, ''),
		       COALESCE(a.city, ''), COALESCE(a.region, '')
		FROM ads a
		JOIN ad_favorites f ON f.ad_id = a.id
		WHERE f.user_id = ?
		ORDER BY f.created_at DESC`, userID)

	if err != nil {
		log.Printf("❌ Ошибка чтения избранного: %v", err)
		sendText(chatID, "⚠️ Не удалось загрузить избранное. Попробуй позже.")
		return
	}
	defer rows.Close()

	type favItem struct {
		ad     Ad
	}
	var items []favItem
	for rows.Next() {
		var a Ad
		var photosJSON string
		if err := rows.Scan(&a.ID, &a.UserID, &a.Title, &a.Desc, &a.Price, &a.Views, &photosJSON, &a.City, &a.Region); err != nil {

			log.Printf("❌ Ошибка чтения строки избранного: %v", err)
			continue
		}
		if photosJSON != "" {
			_ = json.Unmarshal([]byte(photosJSON), &a.Photos)
		}
		items = append(items, favItem{ad: a})
	}
	if err := rows.Err(); err != nil {
		log.Printf("❌ Ошибка чтения избранного: %v", err)
	}

	if len(items) == 0 {
		kb := maxbot.InlineKeyboard()
		kb.AddRow().AddCallback("🔍 Перейти к поиску", schemes.DEFAULT, "nav_search")
		kb.AddRow().AddCallback("⬅️ Назад в меню", schemes.DEFAULT, "back_to_menu")

		msg := maxbot.NewMessage().
			SetChat(chatID).
			SetText("❤️ В избранном пока пусто.\n\nНаходи объявления через поиск и добавляй их сюда!").
			AddKeyboard(kb)
		api.Messages.Send(ctx, msg)
		return
	}

	for _, it := range items {
		a := it.ad
		if len(a.Photos) > 0 {
			if err := sendPhotoByToken(chatID, a.Photos[0]); err != nil {
				log.Printf("❌ Ошибка отправки фото: %v", err)
			}
		}

		desc := a.Desc
		if strings.TrimSpace(desc) == "" {
			desc = "(описание не указано)"
		}
		if runes := []rune(desc); len(runes) > 100 {
			desc = string(runes[:100]) + "…"
		}

		text := fmt.Sprintf(
			"❤️ %s\n💰 %d ₽\n%s📝 %s",
			a.Title, a.Price, adCityLine(a.City, a.Region), desc,
		)



		kb := maxbot.InlineKeyboard()
		kb.AddRow().AddCallback("👁 Открыть", schemes.POSITIVE, fmt.Sprintf("view_ad_%d", a.ID))
		kb.AddRow().AddCallback("💔 Убрать из избранного", schemes.NEGATIVE, fmt.Sprintf("ad_unfav_%d", a.ID))

		msg := maxbot.NewMessage().
			SetChat(chatID).
			SetText(text).
			AddKeyboard(kb)
		api.Messages.Send(ctx, msg)
	}

	kb := maxbot.InlineKeyboard()
	kb.AddRow().AddCallback("⬅️ Назад в меню", schemes.DEFAULT, "back_to_menu")

	msg := maxbot.NewMessage().
		SetChat(chatID).
		SetText("Что дальше?").
		AddKeyboard(kb)
	api.Messages.Send(ctx, msg)
}

// ---------- Инициализация БД ----------
func initDB() error {
	var err error
	db, err = sql.Open("sqlite3", "./vitorg.db")
	if err != nil {
		return fmt.Errorf("ошибка открытия базы: %w", err)
	}
	if err = db.Ping(); err != nil {
		return fmt.Errorf("ошибка подключения: %w", err)
	}

	db.SetMaxOpenConns(5)
	db.SetMaxIdleConns(2)
	db.SetConnMaxLifetime(5 * time.Minute)

	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS users (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id INTEGER NOT NULL UNIQUE,
			chat_id INTEGER NOT NULL,
			username TEXT DEFAULT '',
			first_name TEXT DEFAULT '',
			last_name TEXT DEFAULT '',
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP
		);

		CREATE TABLE IF NOT EXISTS messages (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			chat_id INTEGER NOT NULL,
			message TEXT,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP
		);

		CREATE TABLE IF NOT EXISTS profiles (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id INTEGER NOT NULL UNIQUE,
			chat_id INTEGER NOT NULL,
			max_link TEXT NOT NULL,
			phone TEXT NOT NULL,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP
		);

		CREATE TABLE IF NOT EXISTS states (
			user_id INTEGER PRIMARY KEY,
			state TEXT NOT NULL
		);

		CREATE TABLE IF NOT EXISTS ads (
			id             INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id        INTEGER NOT NULL,
			title          TEXT NOT NULL,
			description    TEXT,
			photo_file_id  TEXT,
			photos         TEXT,
			price          INTEGER,
			status         TEXT DEFAULT 'draft',
			views          INTEGER DEFAULT 0,
			created_at     DATETIME DEFAULT CURRENT_TIMESTAMP
		);


		CREATE TABLE IF NOT EXISTS ad_favorites (
			ad_id      INTEGER NOT NULL,
			user_id    INTEGER NOT NULL,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			UNIQUE(ad_id, user_id)
		);
	`)
	if err != nil {
		return err
	}

if err := initGeoDB(); err != nil {
	log.Fatalf("❌ geo.db: %v", err)
}

	// миграции для существующей базы
	_, _ = db.Exec(`ALTER TABLE ads ADD COLUMN description TEXT`)
	_, _ = db.Exec(`ALTER TABLE ads ADD COLUMN photo_file_id TEXT`)
	_, _ = db.Exec(`ALTER TABLE ads ADD COLUMN photos TEXT`)
	_, _ = db.Exec(`ALTER TABLE ads ADD COLUMN status TEXT DEFAULT 'draft'`)
	_, _ = db.Exec(`ALTER TABLE ads ADD COLUMN views INTEGER DEFAULT 0`)
	_, _ = db.Exec(`ALTER TABLE profiles ADD COLUMN city TEXT DEFAULT ''`)
	_, _ = db.Exec(`ALTER TABLE profiles ADD COLUMN region TEXT DEFAULT ''`)
	_, _ = db.Exec(`ALTER TABLE ads ADD COLUMN city TEXT DEFAULT ''`)
	_, _ = db.Exec(`ALTER TABLE ads ADD COLUMN region TEXT DEFAULT ''`)



	// индексы
	_, _ = db.Exec(`CREATE INDEX IF NOT EXISTS idx_ads_status ON ads(status)`)
	_, _ = db.Exec(`CREATE INDEX IF NOT EXISTS idx_ads_user ON ads(user_id)`)

	return nil
}

func initGeoDB() error {
	var err error
	geoDB, err = sql.Open("sqlite3", "./geo.db")
	if err != nil {
		return fmt.Errorf("ошибка открытия geo.db: %w", err)
	}
	if err = geoDB.Ping(); err != nil {
		return fmt.Errorf("ошибка подключения к geo.db: %w", err)
	}

	rows, err := geoDB.Query(`SELECT city_id, name, COALESCE(region, ''), COALESCE(important, 0) FROM geo`)
	if err != nil {
		return fmt.Errorf("не удалось прочитать города: %w", err)
	}
	defer rows.Close()

	n := 0
	for rows.Next() {
		var c GeoCity
		if rows.Scan(&c.ID, &c.Name, &c.Region, &c.Important) != nil {
			continue
		}
		if c.Name == "" {
			continue
		}
		citiesByID[c.ID] = c
		key := strings.ToLower(strings.TrimSpace(c.Name))
		citiesByKey[key] = append(citiesByKey[key], c.ID)
		n++
	}
	log.Printf("🗺 Загружено городов: %d", n)
	return rows.Err()
}



// точное совпадение; если городов с таким названием несколько — берём важнейший
func findCityID(input string) (int64, bool) {
	key := strings.ToLower(strings.TrimSpace(input))
	key = strings.TrimPrefix(key, "г. ")
	ids, ok := citiesByKey[key]
	if !ok {
		return 0, false
	}
	best := ids[0]
	for _, id := range ids {
		if citiesByID[id].Important > citiesByID[best].Important {
			best = id
		}
	}
	return best, true
}

// поиск по первым буквам: важные города — первыми, дальше по алфавиту
func findCitiesByPrefix(prefix string) []int64 {
	key := strings.ToLower(strings.TrimSpace(prefix))
	key = strings.TrimPrefix(key, "г. ")
	if len([]rune(key)) < 2 {
		return nil
	}
	var res []int64
	for lower, ids := range citiesByKey {
		if strings.HasPrefix(lower, key) {
			res = append(res, ids...)
		}
	}
	sort.Slice(res, func(i, j int) bool {
		a, b := citiesByID[res[i]], citiesByID[res[j]]
		if a.Important != b.Important {
			return a.Important > b.Important
		}
		return a.Name < b.Name
	})
	return res
}






// ---------- Обработка ссылки макс ----------
func extractMaxLink(text string) string {
	// (?:https?://)? — протокол необязателен, \S+ — всё до пробела
	re := regexp.MustCompile(`(?:https?://)?max\.ru/u/\S+`)
	link := re.FindString(text)
	// отрезаем хвостовую пунктуацию, если ссылка стояла в конце предложения
	link = strings.TrimRight(link, ".,!?;:)")
	if link != "" && !strings.HasPrefix(link, "http") {
		link = "https://" + link
	}
	return link
}

// ---------- Обработка телефонного номера ----------
// Возвращает нормализованный номер "+7XXXXXXXXXX" или пустую строку.
func normalizePhone(text string) string {
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, text)

	if len(digits) == 11 && strings.HasPrefix(digits, "8") {
		digits = "7" + digits[1:]
	}
	// 10 цифр без кода страны считаем номером, начинающимся на 7
	if len(digits) == 10 && (strings.HasPrefix(digits, "9")) {
		digits = "7" + digits
	}
	if len(digits) != 11 || !strings.HasPrefix(digits, "7") {
		return ""
	}
	return "+" + digits
}

// getSellerProfile — ссылка MAX и телефон владельца объявления
func getSellerProfile(ownerUserID int64) (maxLink, phone string) {
    db.QueryRow("SELECT max_link, phone FROM profiles WHERE user_id = ?", ownerUserID).
        Scan(&maxLink, &phone)
    return
}

//сохранение города
func saveCity(chatID, userID int64, c GeoCity) {
	if _, err := db.Exec(`UPDATE profiles SET city = ?, region = ? WHERE user_id = ?`, c.Name, c.Region, userID); err != nil {
		log.Printf("❌ Ошибка сохранения города: %v", err)
		sendText(chatID, "❌ Ошибка базы. Попробуй позже.")
		return
	}
	_ = clearState(userID)
	sendText(chatID, "✅ Город сохранён: "+cityWithRegion(c))
	MainMenu(chatID)
}

// город с регионом в скобках, если он есть
func cityWithRegion(c GeoCity) string {
	if c.Region != "" && c.Region != "-" {
		return c.Name + " (" + c.Region + ")"
	}
	return c.Name
}



// Показывает анкету
func GetUserProfile(userID int64) (string, error) {
	var maxLink, phone, city, region string
	err := db.QueryRow(
		`SELECT max_link, phone, COALESCE(city, ''), COALESCE(region, '') FROM profiles WHERE user_id = ?`,
		userID,
	).Scan(&maxLink, &phone, &city, &region)
	if err != nil {
		if err == sql.ErrNoRows {
			return "📭 У тебя пока нет заполненной анкеты. Нажми «Создать анкету» 👇", nil
		}
		return "", err
	}

	result := "👤 Твоя анкета:\n\n"
	if maxLink != "" {
		result += "🔗 Профиль MAX: " + maxLink + "\n"
	} else {
		result += "🔗 Профиль MAX: не указан\n"
	}
	if phone != "" {
		result += "📞 Телефон: " + phone + "\n"
	} else {
		result += "📞 Телефон: не указан\n"
	}
	if city != "" {
		if region != "" && region != "-" {
			result += "🏙 Город: " + city + " (" + region + ")"
		} else {
			result += "🏙 Город: " + city
		}
	} else {
		result += "🏙 Город: не указан"
	}
	return result, nil
}



// ---------- main ----------
func main() {
	token := "f9LHodD0cOKzRHzNVztdKAutfrHCixj-CShrN0URtU7lEvdyDAa9F6ukb-mifTUdt0AN0_zh0U_iwxaKbQfe"
	//token := "f9LHodD0cOLnPVhdWZJf_f5Yl3F5KPJbHsjJg5mErrxLj51fXXPpEMK8DDne3oRIvDgHFQiSJxIJqm1JuaTO" //тестовый
	var err error
	api, err = maxbot.New(token)
	if err != nil {
		panic(err)
	}

	if err := initDB(); err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	updates := make(chan schemes.UpdateInterface)

	go func() {
		for upd := range updates {
			func() {
				defer func() {
					if r := recover(); r != nil {
						log.Printf("💥 PANIC: %v\n%s", r, debug.Stack())
					}
				}()

				switch u := upd.(type) {

				case *schemes.BotStartedUpdate:
					log.Printf("🚪 ВХОД: %+v", u)

					chatID := u.ChatId
					name := strings.TrimSpace(u.User.FirstName + " " + u.User.LastName)

					exists, err := userExistsByChat(chatID)
					if err != nil {
						log.Printf("❌ Ошибка проверки пользователя: %v", err)
						return
					}

					if exists {
						MainMenu(chatID)
					} else {
						if err := registerUser(u.User.UserId, chatID, u.User.FirstName, u.User.LastName); err != nil {
							log.Printf("❌ Ошибка регистрации пользователя: %v", err)
						}
						sendWelcome(chatID, name)
					}

				case *schemes.MessageCreatedUpdate:

					chatID := u.Message.Recipient.ChatId
					text := u.Message.Body.Text
					attachments := u.Message.Body.Attachments

					userID := u.Message.Sender.UserId

					log.Printf("📨 Сообщение: chatID=%d текст='%s' userID=%d вложений=%d",
						chatID, text, userID, len(u.Message.Body.Attachments))
						
					// регистрируем пользователя, если его вдруг нет в базе
					exists, err := userExists(userID)
					if err != nil {
						log.Printf("❌ Ошибка проверки пользователя: %v", err)
					} else if !exists {
						if err := registerUser(userID, chatID,
							u.Message.Sender.FirstName, u.Message.Sender.LastName); err != nil {
							log.Printf("❌ Ошибка регистрации пользователя: %v", err)
						} else {
							log.Printf("🆕 Зарегистрирован новый пользователь: %d", userID)
						}
					}


					// /start обрабатываем ВСЕГДА первым — сбрасываем состояние и показываем меню/приветствие
					if text == "/start" {
						if err := clearState(userID); err != nil {
							log.Printf("❌ Ошибка очистки состояния: %v", err)
						}
						exists, err := userExists(userID)
						if err != nil {
							log.Printf("❌ Ошибка проверки пользователя: %v", err)
							return
						}
						name := strings.TrimSpace(u.Message.Sender.FirstName + " " + u.Message.Sender.LastName)
						if exists {
							MainMenu(chatID)
						} else {
							if err := registerUser(userID, chatID, u.Message.Sender.FirstName, u.Message.Sender.LastName); err != nil {
								log.Printf("❌ Ошибка регистрации пользователя: %v", err)
							}
							sendWelcome(chatID, name)
						}
						return
					}
					
					
					
					if text == "/admin" {
						if isAdmin(userID) {
							sendAdminMenu(chatID)
						} else {
							sendText(chatID, "🚫 Команда недоступна.")
						}
						return
					}

					
					

					state, err := getState(userID)
					if err != nil {
						log.Printf("❌ Ошибка чтения состояния: %v", err)
						return
					}

					switch state {
					case "awaiting_max_link":
						link := extractMaxLink(text)
						log.Printf("🔗 Извлечённая ссылка: '%s' (из текста: '%s')", link, text)
						if link == "" {
							sendText(chatID, "⚠️ Не удалось найти ссылку на профиль MAX. Пришли только ссылку вида https://max.ru/u/....")
							return
						}

						_, err := db.Exec(`INSERT INTO profiles (user_id, chat_id, max_link, phone)
							VALUES (?, ?, ?, '') ON CONFLICT(user_id) DO UPDATE SET
							max_link = excluded.max_link, chat_id = excluded.chat_id`,
							userID, chatID, link)

						if err != nil {
							log.Printf("❌ Ошибка сохранения ссылки: %v", err)
							sendText(chatID, "❌ Ошибка базы. Попробуй ещё раз /start")
							return
						}

						if err := setState(userID, "awaiting_phone"); err != nil {
							log.Printf("❌ ОШИБКА установки состояния: %v", err)
							sendText(chatID, "❌ Что-то пошло не так. Напиши /start")
							return
						}
						sendText(chatID, "📞 Теперь пришли свой телефон (например: +79991234567)")
						return

case "awaiting_phone":
	phone := normalizePhone(text)
	if phone == "" {
		sendText(chatID, "⚠️ Введите номер в формате +79991234567 (11 цифр с кодом 7 или 8)")
		return
	}

	if _, err := db.Exec(`UPDATE profiles SET phone = ? WHERE user_id = ?`, phone, userID); err != nil {
		log.Printf("❌ Ошибка сохранения телефона в БД: %v", err)
		sendText(chatID, "❌ Произошла ошибка при сохранении номера. Попробуйте позже или напишите /start.")
		return
	}

	if err := setState(userID, StateAwaitCity); err != nil {
		log.Printf("❌ Ошибка установки состояния: %v", err)
		sendText(chatID, "❌ Что-то пошло не так. Напиши /start")
		return
	}
	sendText(chatID, "🏙 Из какого ты города? Напиши первые буквы (например: мари)")
	return


case StateAwaitCity:
	text = strings.TrimSpace(text)

	// точное совпадение — сохраняем сразу
	if id, ok := findCityID(text); ok {
		saveCity(chatID, userID, citiesByID[id])
		return
	}


	// иначе — ищем по первым буквам
	matches := findCitiesByPrefix(text)
	if len(matches) == 0 {
		sendText(chatID, "⚠️ Не нашёл такой город. Напиши первые буквы, например: «мари»")
		return
	}
	if len(matches) == 1 {
		c := citiesByID[matches[0]]
		saveCity(chatID, userID, c)
		return
	}

	if len(matches) > 15 {
		sendText(chatID, fmt.Sprintf("🔎 Слишком много вариантов (%d). Напиши больше букв:", len(matches)))
		return
	}
	if len(matches) > 10 {
		matches = matches[:10]
	}

	kb := maxbot.InlineKeyboard()
	for _, id := range matches {
		c := citiesByID[id]
		label := c.Name
		if c.Region != "" && c.Region != "-" {
			label += " · " + c.Region
		}
		kb.AddRow().AddCallback("🏙 "+label, schemes.POSITIVE, fmt.Sprintf("city_%d", id))
	}
	kb.AddRow().AddCallback("⬅️ Назад в меню", schemes.DEFAULT, "back_to_menu")

	msg := maxbot.NewMessage().
		SetChat(chatID).
		SetText("🔎 Уточни город — нажми на нужный:").
		AddKeyboard(kb)
	api.Messages.Send(ctx, msg)
	return




					case StateAwaitAdTitle:
						draft, ok := adDrafts[userID]
						if !ok {
							draft = &AdDraft{UserID: userID}
							adDrafts[userID] = draft
						}
						if strings.TrimSpace(text) == "" {
							sendText(chatID, "⚠️ Название не может быть пустым. Напиши название ещё раз:")
							return
						}
						draft.Title = text
						if err := setState(userID, StateAwaitAdDesc); err != nil {
							log.Printf("❌ Ошибка установки состояния: %v", err)
							return
						}
						sendText(chatID, "💬 Теперь напиши описание объявления (что продаёшь, состояние, цена):")

					case StateAwaitAdDesc:
						draft, ok := adDrafts[userID]
						if !ok {
							sendText(chatID, "❌ Черновик потерялся. Открой «📦 Объявления» и начни заново.")
							_ = clearState(userID)
							return
						}
						draft.Desc = text
						if err := setState(userID, StateAwaitAdPhoto); err != nil {
							log.Printf("❌ Ошибка установки состояния: %v", err)
							return
						}
						kb := maxbot.InlineKeyboard()
						kb.AddRow().AddCallback("⬅️ Назад", schemes.DEFAULT, "back_to_menu")
						msg := maxbot.NewMessage().
							SetChat(chatID).
							SetText("🖼 Пришли фото объявления одним сообщением.").
							AddKeyboard(kb)
						if err := api.Messages.Send(ctx, msg); err != nil {
							log.Printf("❌ Ошибка отправки: %v", err)
						}

					case StateAwaitAdPhoto:
						draft, ok := adDrafts[userID]
						if !ok {
							sendText(chatID, "❌ Черновик потерялся. Открой «📦 Объявления» и начни заново.")
							_ = clearState(userID)
							return
						}

						if len(attachments) > 0 {
							added := 0
							for _, a := range attachments {
								photo, ok := a.(*schemes.PhotoAttachment)
								if !ok {
									continue
								}
								if len(draft.Photos) >= 10 {
									sendText(chatID, "❌ Достигнут лимит 10 фото")
									break
								}
								draft.Photos = append(draft.Photos, photo.Payload.Token)
								added++
							}

							if added > 0 {
								kb := maxbot.InlineKeyboard()
								kb.AddRow().AddCallback("✅ Готово", schemes.POSITIVE, "ad_photo_done")
								kb.AddRow().AddCallback("⬅️ Назад", schemes.DEFAULT, "back_to_menu")

								msg := maxbot.NewMessage().
									SetChat(chatID).
									SetText(fmt.Sprintf(
										"✅ Добавлено: %d\n📊 Всего: %d/10\n\nОтправь ещё фото или нажми «Готово»",
										added, len(draft.Photos),
									)).
									AddKeyboard(kb)
								api.Messages.Send(ctx, msg)
							}
							return
						}

						sendText(chatID, "⚠️ Пришли именно фото. Нажми «Готово», когда закончишь.")
						return

					case StateAwaitAdPrice:
						draft, ok := adDrafts[userID]
						if !ok {
							sendText(chatID, "❌ Черновик потерялся. Открой «📦 Объявления» и начни заново.")
							_ = clearState(userID)
							return
						}

						// вычищаем всё, кроме цифр: «1 500 руб.» → "1500"
						digits := strings.Map(func(r rune) rune {
							if r >= '0' && r <= '9' {
								return r
							}
							return -1
						}, text)

						if digits == "" {
							sendText(chatID, "⚠️ Цена должна быть числом. Например: 1500")
							return
						}
						price, err := strconv.ParseInt(digits, 10, 64)
						if err != nil || price < 0 {
							sendText(chatID, "⚠️ Не понял цену. Напиши просто число, например: 1500")
							return
						}

						draft.Price = price

						// смотрим город из анкеты автора
						var myCity, myRegion string
						db.QueryRow(`SELECT COALESCE(city, ''), COALESCE(region, '') FROM profiles WHERE user_id = ?`, userID).
							Scan(&myCity, &myRegion)

						if myCity != "" {
							if err := setState(userID, StateAwaitAdCity); err != nil {
								log.Printf("❌ Ошибка установки состояния: %v", err)
								return
							}
							// запомним выбор «мой город» в черновике заранее — не обязательно, но удобно
							kb := maxbot.InlineKeyboard()
							label := myCity
							if myRegion != "" && myRegion != "-" {
								label += " (" + myRegion + ")"
							}
							kb.AddRow().AddCallback("🏙 Мой город: "+label, schemes.POSITIVE, "ad_city_mine")
							kb.AddRow().AddCallback("🌍 Другой город", schemes.DEFAULT, "ad_city_other")

							msg := maxbot.NewMessage().
								SetChat(chatID).
								SetText("🏙 Укажи город для объявления:").
								AddKeyboard(kb)
							api.Messages.Send(ctx, msg)
							return
						}

						// города в анкете нет — сразу просим ввести
						if err := setState(userID, StateAwaitAdCity); err != nil {
							log.Printf("❌ Ошибка установки состояния: %v", err)
							return
						}
						sendText(chatID, "🏙 Из какого города твоё объявление? Напиши первые буквы (например: мари)")
						return


					case StateAwaitAdCity:
						draft, ok := adDrafts[userID]
						if !ok {
							sendText(chatID, "❌ Черновик потерялся. Открой «📦 Объявления» и начни заново.")
							_ = clearState(userID)
							return
						}

						// точное совпадение — сохраняем сразу
						if id, ok := findCityID(text); ok {
							c := citiesByID[id]
							draft.City, draft.Region = c.Name, c.Region
							saveAdAndFinish(chatID, userID, draft)
							delete(adDrafts, userID)
							_ = clearState(userID)
							return
						}

						matches := findCitiesByPrefix(text)
						if len(matches) == 0 {
							sendText(chatID, "⚠️ Не нашёл такой город. Напиши первые буквы, например: «мари»")
							return
						}
						if len(matches) == 1 {
							c := citiesByID[matches[0]]
							draft.City, draft.Region = c.Name, c.Region
							saveAdAndFinish(chatID, userID, draft)
							delete(adDrafts, userID)
							_ = clearState(userID)
							return
						}
						if len(matches) > 15 {
							sendText(chatID, fmt.Sprintf("🔎 Слишком много вариантов (%d). Напиши больше букв:", len(matches)))
							return
						}
						if len(matches) > 10 {
							matches = matches[:10]
						}
						kb := maxbot.InlineKeyboard()
						for _, id := range matches {
							c := citiesByID[id]
							label := c.Name
							if c.Region != "" && c.Region != "-" {
								label += " · " + c.Region
							}
							kb.AddRow().AddCallback("🏙 "+label, schemes.POSITIVE, fmt.Sprintf("adcity_%d", id))
						}
						kb.AddRow().AddCallback("⬅️ Назад в меню", schemes.DEFAULT, "back_to_menu")

						msg := maxbot.NewMessage().
							SetChat(chatID).
							SetText("🔎 Уточни город — нажми на нужный:").
							AddKeyboard(kb)
						api.Messages.Send(ctx, msg)
						return







					case StateEditAdTitle:
						adID, ok := editAdTargets[userID]
						if !ok {
							_ = clearState(userID)
							return
						}
						if strings.TrimSpace(text) == "" {
							sendText(chatID, "⚠️ Название не может быть пустым.")
							return
						}
						db.Exec("UPDATE ads SET title = ? WHERE id = ? AND user_id = ?", text, adID, userID)
						_ = clearState(userID)
						sendText(chatID, "✅ Название обновлено!")
						SendAdsList(chatID, userID)

					case StateEditAdDesc:
						adID, ok := editAdTargets[userID]
						if !ok {
							_ = clearState(userID)
							return
						}
						db.Exec("UPDATE ads SET description = ? WHERE id = ? AND user_id = ?", text, adID, userID)
						_ = clearState(userID)
						sendText(chatID, "✅ Описание обновлено!")
						SendAdsList(chatID, userID)

					case StateEditAdPrice:
						adID, ok := editAdTargets[userID]
						if !ok {
							_ = clearState(userID)
							return
						}
						digits := strings.Map(func(r rune) rune {
							if r >= '0' && r <= '9' {
								return r
							}
							return -1
						}, text)
						if digits == "" {
							sendText(chatID, "⚠️ Цена должна быть числом. Например: 1500")
							return
						}
						price, _ := strconv.ParseInt(digits, 10, 64)
						db.Exec("UPDATE ads SET price = ? WHERE id = ? AND user_id = ?", price, adID, userID)
						_ = clearState(userID)
						sendText(chatID, "✅ Цена обновлена!")
						SendAdsList(chatID, userID)
						
						
						
					case StateAdminBroadcast:
						if isAdmin(userID) {
							handleAdminBroadcastText(chatID, userID, text)
						}
						return

											
						
						
						

					case StateAwaitSearchQuery:
						q := strings.TrimSpace(text)
						if len([]rune(q)) < 2 {
							sendText(chatID, "⚠️ Запрос слишком короткий. Напиши слово из названия или описания:")
							return
						}
						ads, err := searchPublishedAds(q, userID)
						if err != nil {
							log.Printf("❌ Ошибка поиска: %v", err)
							sendText(chatID, "❌ Поиск не удался. Попробуй позже.")
							return
						}
						_ = clearState(userID)
						SendSearchResults(chatID, userID, q, ads)
						return
					}

				case *schemes.MessageCallbackUpdate:
					chatID := u.Message.Recipient.ChatId
					userID := u.Callback.User.UserId

					log.Printf("🔘 НАЖАТА КНОПКА: chatID=%d payload=%s userID=%d",
						chatID, u.Callback.Payload, userID)

					
					
					
					if strings.HasPrefix(u.Callback.Payload, "adm_") {
						if isAdmin(userID) {
							handleAdminCallback(chatID, userID, u.Callback.Payload)
						}
						return
					}

// ——— Выбор города из подсказок ———
if strings.HasPrefix(u.Callback.Payload, "city_") {
	idStr := strings.TrimPrefix(u.Callback.Payload, "city_")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		sendText(chatID, "⚠️ Не понял выбор города. Попробуй заново через /start")
		return
	}
	c, ok := citiesByID[id]
	if !ok {
		sendText(chatID, "⚠️ Такого города нет в справочнике. Попробуй заново через /start")
		return
	}
	saveCity(chatID, userID, c)
	return
}


					// ——— Выбор города для объявления ———
					if strings.HasPrefix(u.Callback.Payload, "adcity_") {
						draft, ok := adDrafts[userID]
						if !ok {
							sendText(chatID, "❌ Черновик потерялся. Начни заново через «📦 Объявления».")
							return
						}
						idStr := strings.TrimPrefix(u.Callback.Payload, "adcity_")
						id, err := strconv.ParseInt(idStr, 10, 64)
						if err != nil {
							sendText(chatID, "⚠️ Не понял выбор. Попробуй заново.")
							return
						}
						c, ok := citiesByID[id]
						if !ok {
							sendText(chatID, "⚠️ Такого города нет в справочнике.")
							return
						}
						draft.City, draft.Region = c.Name, c.Region
						saveAdAndFinish(chatID, userID, draft)
						delete(adDrafts, userID)
						_ = clearState(userID)
						return
					}

					switch u.Callback.Payload {
					case "ad_city_mine":
						draft, ok := adDrafts[userID]
						if !ok {
							sendText(chatID, "❌ Черновик потерялся. Начни заново через «📦 Объявления».")
							return
						}
						var myCity, myRegion string
						db.QueryRow(`SELECT COALESCE(city, ''), COALESCE(region, '') FROM profiles WHERE user_id = ?`, userID).
							Scan(&myCity, &myRegion)
						if myCity == "" {
							// анкеты с городом нет — просим ввести
							if err := setState(userID, StateAwaitAdCity); err != nil {
								log.Printf("❌ Ошибка установки состояния: %v", err)
								return
							}
							sendText(chatID, "🏙 В твоей анкете нет города. Напиши первые буквы города объявления (например: мари)")
							return
						}
						draft.City, draft.Region = myCity, myRegion
						saveAdAndFinish(chatID, userID, draft)
						delete(adDrafts, userID)
						_ = clearState(userID)
						return

					case "ad_city_other":
						if _, ok := adDrafts[userID]; !ok {
							sendText(chatID, "❌ Черновик потерялся. Начни заново через «📦 Объявления».")
							return
						}
						if err := setState(userID, StateAwaitAdCity); err != nil {
							log.Printf("❌ Ошибка установки состояния: %v", err)
							return
						}
						sendText(chatID, "🏙 Напиши первые буквы города объявления (например: мари)")
						return
					}
					
					
					
					
					// ——— Просмотр объявления (из списка, поиска и избранного) ———
					if strings.HasPrefix(u.Callback.Payload, "view_ad_") {
						idStr := strings.TrimPrefix(u.Callback.Payload, "view_ad_")
						adID, err := strconv.ParseInt(idStr, 10, 64)
						if err != nil {
							sendText(chatID, "❌ Не удалось открыть объявление.")
							return
						}

						ad, err := getAdByID(adID)
						if err != nil {
							sendText(chatID, "❌ Объявление не найдено.")
							return
						}

						// свой просмотр не считаем
						if ad.UserID != userID {
							db.Exec("UPDATE ads SET views = views + 1 WHERE id = ?", adID)
						}

						for _, token := range ad.Photos {
							if err := sendPhotoByToken(chatID, token); err != nil {
								log.Printf("❌ Ошибка отправки фото: %v", err)
							}
						}

						desc := ad.Desc
						if strings.TrimSpace(desc) == "" {
							desc = "(описание не указано)"
						}
						text := fmt.Sprintf(
							"📦 %s\n💰 %d ₽\n%s📝 %s",
							ad.Title, ad.Price, adCityLine(ad.City, ad.Region), desc,
						)

						// счётчики видит только хозяин объявления
						if ad.UserID == userID {
							text += fmt.Sprintf("\n👁 %d · ❤️ %d", ad.Views, favoriteCount(adID))
						}


    // 3. Клавиатура карточки — без рискованных кнопок
    kb := maxbot.InlineKeyboard()

    if ad.UserID != userID {
        var already int
        db.QueryRow("SELECT COUNT(*) FROM ad_favorites WHERE ad_id = ? AND user_id = ?",
            adID, userID).Scan(&already)
        if already == 0 {
            kb.AddRow().AddCallback("❤️ В избранное", schemes.DEFAULT,
                fmt.Sprintf("ad_fav_%d", adID))
        } else {
            kb.AddRow().AddCallback("💔 Убрать из избранного", schemes.DEFAULT,
                fmt.Sprintf("ad_unfav_%d", adID))
        }
    }
        backLabel, backPayload := "⬅️ К объявлениям", "nav_ads"
		switch viewContext[userID] {
		case "search":
			backLabel, backPayload = "⬅️ К результатам поиска", "search_repeat"
		case "favorites":
			backLabel, backPayload = "⬅️ К избранному", "nav_favorites"
		}
		kb.AddRow().AddCallback(backLabel, schemes.DEFAULT, backPayload)


    msg := maxbot.NewMessage().
        SetChat(chatID).
        SetText(text).
        AddKeyboard(kb)
    if err := api.Messages.Send(ctx, msg); err != nil {
        log.Printf("❌ Ошибка отправки карточки: %v", err)
        return
    }

    // 4. Контакты продавца — отдельным сообщением
    if ad.UserID != userID {
        sellerLink, sellerPhone := getSellerProfile(ad.UserID)

        if sellerLink != "" {
            ckb := maxbot.InlineKeyboard()
            ckb.AddRow().AddLink("💬 Написать продавцу", schemes.DEFAULT, sellerLink)
            cmsg := maxbot.NewMessage().
                SetChat(chatID).
                SetText("💬 Написать продавцу:").
                AddKeyboard(ckb)
            if err := api.Messages.Send(ctx, cmsg); err != nil {
                log.Printf("❌ Ошибка отправки контактов: %v", err)
            }
        }

        if sellerPhone != "" {
            // tel: в кнопках MAX не принимает, поэтому номер отправляем текстом
            sendText(chatID, "📞 Телефон продавца: "+sellerPhone)
        }
    }




					
						return
					}

					// ——— В избранное / из избранного ———
					if strings.HasPrefix(u.Callback.Payload, "ad_fav_") {
						idStr := strings.TrimPrefix(u.Callback.Payload, "ad_fav_")
						adID, _ := strconv.ParseInt(idStr, 10, 64)

						_, err := db.Exec(`INSERT INTO ad_favorites (ad_id, user_id) VALUES (?, ?)
							ON CONFLICT(ad_id, user_id) DO NOTHING`, adID, userID)
						if err != nil {
							log.Printf("❌ Ошибка добавления в избранное: %v", err)
							sendText(chatID, "❌ Не получилось добавить. Попробуй позже.")
							return
						}
						sendText(chatID, "❤️ Добавлено в избранное!")
						return
					}

					if strings.HasPrefix(u.Callback.Payload, "ad_unfav_") {
						idStr := strings.TrimPrefix(u.Callback.Payload, "ad_unfav_")
						adID, _ := strconv.ParseInt(idStr, 10, 64)

						db.Exec("DELETE FROM ad_favorites WHERE ad_id = ? AND user_id = ?", adID, userID)
						sendText(chatID, "💔 Убрано из избранного.")
						return
					}

					// ——— Кнопки объявлений с ID (ad_edit_12, ad_publish_5, ad_delete_7) ———
					if strings.HasPrefix(u.Callback.Payload, "ad_edit_") {
						idStr := strings.TrimPrefix(u.Callback.Payload, "ad_edit_")
						adID, err := strconv.ParseInt(idStr, 10, 64)
						if err != nil {
							sendText(chatID, "❌ Не удалось открыть объявление.")
							return
						}
						editAdTargets[userID] = adID

						kb := maxbot.InlineKeyboard()
						kb.AddRow().AddCallback("📝 Название", schemes.DEFAULT, "edit_ad_title")
						kb.AddRow().AddCallback("💬 Описание", schemes.DEFAULT, "edit_ad_desc")
						kb.AddRow().AddCallback("💰 Цена", schemes.DEFAULT, "edit_ad_price")
						backLabel, backPayload := "⬅️ К объявлениям", "nav_ads"
						switch viewContext[userID] {
						case "search":
							backLabel, backPayload = "⬅️ К результатам поиска", "search_repeat"
						case "favorites":
							backLabel, backPayload = "⬅️ К избранному", "nav_favorites"
						}
						kb.AddRow().AddCallback(backLabel, schemes.DEFAULT, backPayload)


						msg := maxbot.NewMessage().
							SetChat(chatID).
							SetText("✏️ Что редактируем?").
							AddKeyboard(kb)
						api.Messages.Send(ctx, msg)
						return
					}

					if strings.HasPrefix(u.Callback.Payload, "ad_publish_") {
						idStr := strings.TrimPrefix(u.Callback.Payload, "ad_publish_")
						adID, _ := strconv.ParseInt(idStr, 10, 64)

						var status string
						db.QueryRow("SELECT status FROM ads WHERE id = ? AND user_id = ?", adID, userID).Scan(&status)

						newStatus := "published"
						label := "✅ Объявление опубликовано! Теперь его видят другие пользователи."
						if status == "published" {
							newStatus = "draft"
							label = "🚫 Объявление снято с публикации."
						}
						db.Exec("UPDATE ads SET status = ? WHERE id = ?", newStatus, adID)
						sendText(chatID, label)
						SendAdsList(chatID, userID)
						return
					}

					if strings.HasPrefix(u.Callback.Payload, "ad_delete_confirm_") {
						idStr := strings.TrimPrefix(u.Callback.Payload, "ad_delete_confirm_")
						adID, _ := strconv.ParseInt(idStr, 10, 64)

						if _, err := db.Exec("DELETE FROM ads WHERE id = ? AND user_id = ?", adID, userID); err != nil {
							log.Printf("❌ Ошибка удаления: %v", err)
							sendText(chatID, "❌ Не удалось удалить объявление.")
							return
						}
						delete(editAdTargets, userID)
						sendText(chatID, "🗑 Объявление удалено.")
						SendAdsList(chatID, userID)
						return
					}

					if strings.HasPrefix(u.Callback.Payload, "ad_delete_") {
						idStr := strings.TrimPrefix(u.Callback.Payload, "ad_delete_")
						adID, _ := strconv.ParseInt(idStr, 10, 64)

						kb := maxbot.InlineKeyboard()
						kb.AddRow().
							AddCallback("✅ Да, удалить", schemes.NEGATIVE, fmt.Sprintf("ad_delete_confirm_%d", adID)).
							AddCallback("❌ Нет", schemes.DEFAULT, "nav_ads")

						msg := maxbot.NewMessage().
							SetChat(chatID).
							SetText("❓ Точно удалить объявление?").
							AddKeyboard(kb)
						api.Messages.Send(ctx, msg)
						return
					}

					// ——— Обычные кнопки ———
					switch u.Callback.Payload {

					case "start_profile":
						if err := setState(userID, "awaiting_max_link"); err != nil {
							log.Printf("❌ ОШИБКА установки состояния: %v", err)
							sendText(chatID, "❌ Что-то пошло не так.")
							return
						}
						sendText(chatID, "📝 Создаём анкету.\n\nПришли ссылку на твой профиль MAX (например: https://max.ru/имя)")

					case "show_profile":
						sendProfileMenu(chatID, userID)

					case "nav_search":
						if err := setState(userID, StateAwaitSearchQuery); err != nil {
							log.Printf("❌ Ошибка установки состояния: %v", err)
							sendText(chatID, "❌ Что-то пошло не так. Напиши /start")
							return
						}
						sendText(chatID, "🔍 Что ищем?\n\nНапиши слово из названия или описания объявления (например: «велосипед»):")

					case "nav_favorites":
						SendFavoritesList(chatID, userID)

					case "nav_ads":
						SendAdsList(chatID, userID)

					case "start_create_ad":
						adDrafts[userID] = &AdDraft{UserID: userID}
						sendText(chatID, "📝 Напиши **название** объявления (например: «Велосипед б/у»):")
						setState(userID, StateAwaitAdTitle)

					case "ad_photo_done":
						draft, ok := adDrafts[userID]
						if !ok || len(draft.Photos) == 0 {
							sendText(chatID, "❌ Сначала пришли хотя бы одно фото.")
							return
						}
						if err := setState(userID, StateAwaitAdPrice); err != nil {
							log.Printf("❌ Ошибка установки состояния: %v", err)
							return
						}
						sendText(chatID, fmt.Sprintf(
							"📸 Фото: %d шт.\n💰 Теперь укажи цену в рублях (просто число, например: 1500)",
							len(draft.Photos),
						))

					case "edit_ad_title":
						if _, ok := editAdTargets[userID]; !ok {
							sendText(chatID, "❌ Сначала выбери объявление в списке.")
							return
						}
						setState(userID, StateEditAdTitle)
						sendText(chatID, "📝 Пришли новое название:")

					case "edit_ad_desc":
						if _, ok := editAdTargets[userID]; !ok {
							sendText(chatID, "❌ Сначала выбери объявление в списке.")
							return
						}
						setState(userID, StateEditAdDesc)
						sendText(chatID, "💬 Пришли новое описание:")

					case "edit_ad_price":
						if _, ok := editAdTargets[userID]; !ok {
							sendText(chatID, "❌ Сначала выбери объявление в списке.")
							return
						}
						setState(userID, StateEditAdPrice)
						sendText(chatID, "💰 Пришли новую цену (число):")

					case "back_to_menu":
						delete(adDrafts, userID)
						delete(editAdTargets, userID)
						_ = clearState(userID)
						MainMenu(chatID)
						
						
						
					case "search_repeat":
						q := lastSearch[userID]
						if q == "" {
							// запрос потерялся после перезапуска бота — просим ввести заново
							if err := setState(userID, StateAwaitSearchQuery); err != nil {
								log.Printf("❌ Ошибка установки состояния: %v", err)
							}
							sendText(chatID, "🔍 Что ищем? Напиши слово или фразу:")
							return
						}
						ads, err := searchPublishedAds(q, userID)
						if err != nil {
							log.Printf("❌ Ошибка поиска: %v", err)
							sendText(chatID, "⚠️ Поиск не удался. Попробуй позже.")
							return
						}
						SendSearchResults(chatID, userID, q, ads)
						
						
						
						
						

					case "start":
						sendText(chatID, "🚀 Кнопка работает")
					}

				default:
					log.Printf("❓ Неизвестный тип апдейта: %T", upd)
				}
			}()
		}
	}()

	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		log.Printf("🌐 Входящий запрос: %s %s от %s", r.Method, r.URL.Path, r.RemoteAddr)
		api.GetUpdateHandler(updates, "")(w, r)
	})

	srv := &http.Server{
		Addr:         ":8081",
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 10 * time.Second,
	}
	log.Println("🚀 Webhook бот запущен на :8081")
	log.Fatal(srv.ListenAndServe())
}

