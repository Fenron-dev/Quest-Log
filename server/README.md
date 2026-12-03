# Quest-Log-Server

Der Server ist der einzige Ort, an dem Zugangsdaten externer Systeme (z. B. der ITFlow-API-Schlüssel) liegen. Die App spricht nur mit ihm.

## Voraussetzungen

- PostgreSQL ab Version 14 mit einer eigenen Datenbank und einem eigenen Benutzer
- TLS: entweder ein eigenes Zertifikat oder ein Reverse-Proxy (nginx, Caddy, Traefik) davor, der HTTPS übernimmt

Das fertige Programm für Linux (x86-64 und ARM64) liegt nach jedem CI-Lauf unter **Actions → Artifacts → questlog-server-linux**.

## Konfiguration

Alle Einstellungen kommen aus Umgebungsvariablen. Eine Vorlage mit Platzhaltern steht in [`.env.example`](.env.example).

| Variable | Bedeutung |
| --- | --- |
| `QUESTLOG_DATABASE_URL` | PostgreSQL-Verbindung (Pflicht) |
| `QUESTLOG_TLS_CERT`, `QUESTLOG_TLS_KEY` | Zertifikat und Schlüssel, wenn der Server TLS selbst macht |
| `QUESTLOG_TLS_BY_PROXY` | `true`, wenn ein Reverse-Proxy davor TLS übernimmt |
| `QUESTLOG_TRUSTED_PROXIES` | Adressen der Proxys, deren `X-Forwarded-For` gilt (z. B. `127.0.0.1`) |
| `QUESTLOG_LISTEN` | Adresse und Port (Standard `:8443` mit eigenem TLS, sonst `:8080`) |
| `ITFLOW_URL`, `ITFLOW_API_KEY` | ITFlow-Anbindung (optional) |
| `ITFLOW_POLL_INTERVAL` | wie oft ITFlow abgefragt wird (Standard `10m`) |

Ohne TLS-Einstellung startet der Server nicht.

## Einrichten

```bash
# 1. Datenbankschema anlegen (passiert beim Start auch automatisch)
questlog-server migrate

# 2. Benutzer anlegen – das Passwort wird einmal angezeigt
questlog-server user add techniker

# 3. Starten
questlog-server serve
```

Passwort vergessen oder ein Gerät verloren: `questlog-server user reset-password techniker` vergibt ein neues Passwort und meldet alle Geräte ab.

Für Container-Healthchecks gibt es `questlog-server healthcheck` (Exit-Code 0, wenn die Datenbank antwortet).

### Hinter nginx

```nginx
location / {
    proxy_pass http://127.0.0.1:8080;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
}
```

Dazu `QUESTLOG_TLS_BY_PROXY=true`, `QUESTLOG_LISTEN=127.0.0.1:8080` und `QUESTLOG_TRUSTED_PROXIES=127.0.0.1`.

## Sicherheit

- Passwörter liegen nur als PBKDF2-Hash vor, Tokens nur als SHA-256-Hash.
- Zugriffstokens gelten 15 Minuten, Refresh-Tokens 60 Tage und werden bei jeder Verwendung ersetzt. Taucht ein bereits ersetztes Refresh-Token wieder auf, beendet der Server die Sitzung.
- Anmeldeversuche und Anfragen sind pro Adresse begrenzt.
- Logs enthalten keine Adressen, Namen, Tokens oder Anfrageinhalte; das Audit-Log nur Aktion, Zeit, Benutzer-ID und Ergebnis.

## ITFlow

Ist `ITFLOW_URL` gesetzt, liest der Server beim Start und danach alle `ITFLOW_POLL_INTERVAL` die Kunden und Tickets aus ITFlow und hält eine Kopie in der Datenbank. Gespeichert werden nur Nummer, Betreff, Status, Kunde und Datumsangaben, keine Tickettexte oder Kontakte. Die App liest nur diese Kopie.

- Liefert ITFlow plötzlich keine Einträge mehr, behält der Server die vorhandene Kopie und meldet das Problem im Status.
- Zeit bucht der Server als **interne** Antwort mit Arbeitszeit auf das Ticket. Kunden bekommen davon keine E-Mail.
- Jede Buchung trägt eine ID der App. Wiederholt die App eine Buchung, etwa nach einem Verbindungsabbruch, bucht der Server nicht doppelt.
- Der API-Schlüssel muss Kunden und Tickets lesen und Ticketantworten anlegen dürfen. ITFlow muss aktuell genug sein, dass es `ticket_replies/create` gibt. Das Prüfwerkzeug (siehe unten) zeigt beides an.

## API (Auszug)

| Methode und Pfad | Zweck |
| --- | --- |
| `POST /api/v1/auth/login` | Anmelden mit `username`, `password`, `device` |
| `POST /api/v1/auth/refresh` | neues Token-Paar mit `refresh_token` |
| `POST /api/v1/auth/logout` | Sitzung beenden |
| `GET /api/v1/me` | angemeldeter Benutzer |
| `GET /api/v1/itflow/status` | Stand der ITFlow-Synchronisierung |
| `GET /api/v1/itflow/clients` | Kunden aus ITFlow |
| `GET /api/v1/itflow/tickets` | offene Tickets; `client_id` und `include_closed=true` optional |
| `POST /api/v1/itflow/sync` | Synchronisierung vorziehen (höchstens einmal pro Minute) |
| `POST /api/v1/itflow/tickets/{id}/time` | Zeit buchen mit `booking_id` (UUID), `minutes`, `note` |

Fehler kommen als `{"error": "<code>"}` ohne interne Details. Lehnt ITFlow eine Buchung ab, steht ITFlows Begründung zusätzlich in `message`.

## Entwicklung

```bash
go vet ./... && go test -race ./...
```

Die Datenbanktests brauchen PostgreSQL und laufen in der CI. Lokal werden sie übersprungen, außer `QUESTLOG_TEST_DATABASE_URL` ist gesetzt.

Das Prüfwerkzeug für die ITFlow-API: `ITFLOW_URL=… ITFLOW_API_KEY=… go run ./cmd/itflow-probe`.
