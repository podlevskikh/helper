// Команда tgstub — заглушка Telegram для ручной проверки чата поддержки: темы, сообщения и кнопки на http://localhost:8099.
// Как запустить вместе с сервером — docs/ops/support-chat.md.
package main

import (
	"encoding/json"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"

	"podlevskikh/awesomeProject/internal/support/tgfake"
)

const page = `<!doctype html><meta charset="utf-8"><title>Telegram (заглушка)</title>
<style>body{font:15px system-ui;max-width:640px;margin:24px auto;padding:0 12px}.m{padding:8px 12px;margin:6px 0;background:#eee;border-radius:10px;white-space:pre-wrap}.me{background:#f6e3c0;margin-left:80px}</style>
<h1>Группа поддержки (заглушка)</h1>
{{range .}}<h2>{{.Name}}{{if .Closed}} · закрыта{{end}}</h2>
{{$t := .ID}}{{range .Msgs}}<div class="m{{if not .FromBot}} me{{end}}">{{.Text}}{{if .Photos}}[фото, {{.Photos}} байт]{{end}}
{{$m := .ID}}{{range .Buttons}}<form method="post" action="/press" style="display:inline"><input type="hidden" name="m" value="{{$m}}"><button name="d" value="{{.Data}}">{{.Text}}</button></form> {{end}}
{{if .FromBot}}<form method="post" action="/react" style="display:inline"><button name="m" value="{{$m}}">👍</button></form>{{else}}<form method="post" action="/edit"><input type="hidden" name="t" value="{{$t}}"><input type="hidden" name="m" value="{{$m}}"><input name="x" placeholder="исправить"></form>{{end}}</div>{{end}}
<form method="post" action="/say"><input type="hidden" name="t" value="{{.ID}}"><input name="x" size="50" placeholder="Сообщение"> <button>Отправить</button></form>
{{else}}<p>Пока никто не писал.</p>{{end}}`

func main() {
	port := os.Getenv("PORT")
	if port == "" {
		port = "8099"
	}
	s := tgfake.New(-1001, 1)
	tpl := template.Must(template.New("").Parse(page))
	mux := http.NewServeMux()
	num := func(r *http.Request, k string) int64 { n, _ := strconv.ParseInt(r.FormValue(k), 10, 64); return n }
	act := func(f func(r *http.Request) map[string]any) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			out, err := s.Push(f(r))
			log.Printf("вебхук: %s %v", out, err)
			http.Redirect(w, r, "/", http.StatusSeeOther)
		}
	}
	mux.HandleFunc("/say", act(func(r *http.Request) map[string]any { _, u := s.Say(s.Agent, num(r, "t"), r.FormValue("x")); return u }))
	mux.HandleFunc("/edit", act(func(r *http.Request) map[string]any {
		return s.Edit(s.Agent, num(r, "t"), num(r, "m"), r.FormValue("x"))
	}))
	mux.HandleFunc("/press", act(func(r *http.Request) map[string]any { return s.Press(s.Agent, num(r, "m"), r.FormValue("d")) }))
	mux.HandleFunc("/react", act(func(r *http.Request) map[string]any { return s.React(s.Agent, num(r, "m")) }))
	mux.HandleFunc("/state", func(w http.ResponseWriter, _ *http.Request) {
		t, m := s.State()
		_ = json.NewEncoder(w).Encode(map[string]any{"topics": t, "messages": m})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/bot") {
			s.ServeHTTP(w, r)
			return
		}
		type view struct {
			tgfake.Topic
			Msgs []tgfake.Msg
		}
		topics, msgs := s.State()
		var vs []view
		for _, t := range topics {
			v := view{Topic: t}
			for _, m := range msgs {
				if m.Topic == t.ID {
					v.Msgs = append(v.Msgs, m)
				}
			}
			vs = append(vs, v)
		}
		_ = tpl.Execute(w, vs)
	})
	fmt.Println("Telegram-заглушка: http://localhost:" + port + "  группа -1001, отвечающий 1")
	log.Fatal(http.ListenAndServe("127.0.0.1:"+port, mux))
}
