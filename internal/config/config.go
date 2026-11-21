package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // в distroless нет базы часовых поясов
)

type Config struct {
	BotToken    string
	DatabaseURL string
	AdminIDs    []int64 // кому разрешено пользоваться ботом
	Location    *time.Location
	// ReadOnlyPassword — пароль роли vortex_ro для pgweb; пусто — роль без входа.
	ReadOnlyPassword string
}

func Load() (Config, error) {
	c := Config{
		BotToken:         os.Getenv("BOT_TOKEN"),
		DatabaseURL:      os.Getenv("DATABASE_URL"),
		ReadOnlyPassword: os.Getenv("READONLY_PASSWORD"),
	}
	if c.DatabaseURL == "" {
		return c, fmt.Errorf("DATABASE_URL is not set")
	}
	if c.BotToken == "" {
		return c, fmt.Errorf("BOT_TOKEN is not set")
	}
	tz := os.Getenv("TIMEZONE")
	if tz == "" {
		tz = "Europe/Moscow"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return c, fmt.Errorf("TIMEZONE: %w", err)
	}
	c.Location = loc
	for _, s := range strings.Split(os.Getenv("ADMIN_IDS"), ",") {
		if s = strings.TrimSpace(s); s == "" {
			continue
		}
		id, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return c, fmt.Errorf("ADMIN_IDS: %q: %w", s, err)
		}
		c.AdminIDs = append(c.AdminIDs, id)
	}
	return c, nil
}
