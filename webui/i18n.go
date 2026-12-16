package main

import (
	"errors"
	"fmt"
)

// Msg ist ein zweisprachiger Text für die Weboberfläche. Er wird als {"de": …, "en": …}
// an den Browser geschickt; die Oberfläche zeigt die gewählte Sprache an.
// Msg erfüllt error, damit Fehler ihre Übersetzung durch den Aufrufstapel mitnehmen.
type Msg struct {
	DE string `json:"de"`
	EN string `json:"en"`
}

// T erzeugt einen zweisprachigen Text.
func T(de, en string) Msg { return Msg{DE: de, EN: en} }

// Tf erzeugt einen zweisprachigen Text mit denselben Format-Argumenten für beide Sprachen.
func Tf(de, en string, args ...any) Msg {
	return Msg{DE: fmt.Sprintf(de, args...), EN: fmt.Sprintf(en, args...)}
}

func (m Msg) Error() string { return m.EN }

// IsZero meldet einen leeren Text.
func (m Msg) IsZero() bool { return m.DE == "" && m.EN == "" }

// Plain macht aus einem nicht übersetzten Text (z. B. Fehlermeldungen von Nebula) einen Msg.
func Plain(s string) Msg { return Msg{DE: s, EN: s} }

// AsMsg holt die Übersetzung aus einem Fehler; fremde Fehler werden unverändert übernommen.
func AsMsg(err error) Msg {
	if err == nil {
		return Msg{}
	}
	var m Msg
	if errors.As(err, &m) {
		return m
	}
	return Plain(err.Error())
}

// Wrap stellt einem Fehler einen übersetzten Präfix voran, z. B. „Start fehlgeschlagen: “.
func Wrap(prefix Msg, err error) Msg {
	inner := AsMsg(err)
	return Msg{DE: prefix.DE + inner.DE, EN: prefix.EN + inner.EN}
}

// optMsg liefert nil für einen leeren Text, damit JSON-Felder mit omitempty entfallen.
func optMsg(m Msg) *Msg {
	if m.IsZero() {
		return nil
	}
	return &m
}
