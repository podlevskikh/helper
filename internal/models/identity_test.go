package models

import (
	"sync"
	"testing"

	"gorm.io/gorm/schema"
)

// LANG-21: язык по умолчанию — английский и в самой базе, не только в pickLocale.
func TestUserLocaleDefault(t *testing.T) {
	s, err := schema.Parse(&User{}, &sync.Map{}, schema.NamingStrategy{})
	if err != nil {
		t.Fatal(err)
	}
	if got := s.LookUpField("Locale").DefaultValue; got != "en" {
		t.Errorf("users.locale: по умолчанию %q, ждали en", got)
	}
}
