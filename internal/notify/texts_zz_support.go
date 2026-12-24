package notify

// Имя основательницы в пуше об ответе поддержки — на всех языках.
func init() {
	for l, name := range map[string]string{"en": "Tanya", "ru": "Таня", "uk": "Таня", "es": "Tania", "el": "Τάνια",
		"ar": "تانيا", "id": "Tanya", "fil": "Tanya", "ne": "तान्या", "si": "තාන්යා"} {
		catalogs[l]["support.tanya"] = name
	}
}
