// Package input — разбор пользовательского ввода: суммы и даты.
package input

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var moneyRe = regexp.MustCompile(`^\d+([.,]\d{1,2})?$`)

// Money разбирает неотрицательную сумму «5600», «5 600», «1234,5» → десятичная строка для numeric и float для показа.
func Money(s string) (dec string, v float64, err error) {
	s = strings.Join(strings.Fields(s), "")
	if !moneyRe.MatchString(s) {
		return "", 0, fmt.Errorf("«%s» — не сумма; примеры: 5600, 1234,50", s)
	}
	dec = strings.Replace(s, ",", ".", 1)
	v, err = strconv.ParseFloat(dec, 64)
	return dec, v, err
}

// Date разбирает «ДД.ММ» (год берётся из now) или «ДД.ММ.ГГГГ».
func Date(s string, now time.Time) (time.Time, error) {
	s = strings.TrimSpace(s)
	for _, layout := range []string{"02.01.2006", "2.1.2006", "02.01.06"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, nil
		}
	}
	for _, layout := range []string{"02.01", "2.1"} {
		if t, err := time.Parse(layout, s); err == nil {
			return time.Date(now.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC), nil
		}
	}
	return time.Time{}, errors.New("дата в формате ДД.ММ или ДД.ММ.ГГГГ, например 27.10")
}

// Day — дата без времени (в UTC) для полей date.
func Day(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}
