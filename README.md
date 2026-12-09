# vpn-tg

Telegram bot for creating 3x-ui clients from an admin-only button UI.

## Features

- Admin-only access.
- Add admins by Telegram ID.
- Add admins by `@username` after the user has sent any message to the bot.
- Remove admins, but never remove the last admin.
- Create a 3x-ui client for a configured inbound by entering only the client email.
- List and delete existing 3x-ui clients for the configured inbound.
- Show client connection links, subscription URL, and QR codes from dynamic client buttons.
- Flexible `.env` configuration.

## Setup

1. Install Go 1.22+.
2. Copy `.env.example` to `.env` and fill in values.
3. Install dependencies:

```bash
go mod tidy
```

4. Run:

```bash
go run ./cmd/bot
```

## Docker

Copy `.env.example` to `.env`, fill in values, then run:

```bash
docker compose up -d --build
```

View logs:

```bash
docker compose logs -f bot
```

Stop:

```bash
docker compose down
```

Admin storage is mounted as a Docker volume at `/data/admins.json`.

## Notes

`INITIAL_ADMIN_IDS` are merged into `ADMINS_FILE` on startup. Keep at least one ID there for the first launch; the bot refuses to start without any admin.

`USERS_FILE` stores Telegram users who have interacted with the bot. This is required for adding admins by `@username`, because Telegram Bot API does not resolve arbitrary usernames to user IDs.

The bot detects the modern clients API with `GET /panel/api/clients/list`.
Only HTTP 404/405 selects the legacy API; authentication errors, invalid responses,
and server errors stop the operation. Failed writes are never retried against a
different API, since a panel can partially apply a request.

Modern 3x-ui endpoints:

- `GET /panel/api/clients/list` (filtered locally by `XUI_INBOUND_ID`)
- `POST /panel/api/clients/add` (JSON `{client, inboundIds}`)
- `GET /panel/api/clients/links/:email`
- `POST /panel/api/clients/:email/detach` (JSON `{inboundIds}`)

Delete removes access from the configured inbound only. On the modern API, the
client record remains in the panel, including any other inbound or external config
attachments. To permanently delete a record, use the panel. Creating an email that
already exists is rejected; use the panel to attach an existing client again.
Modern protocol links include all of that client's attached inbounds.

Legacy endpoints remain supported:

- `GET /panel/api/inbounds/get/:id`
- `GET /panel/api/inbounds/getClientLinks/:id/:email`
- `POST /panel/api/inbounds/addClient`
- `POST /panel/api/inbounds/:id/delClientByEmail/:email`

Inbound `settings` can be a nested JSON object or a JSON-encoded string.
The modern client's numeric database ID is used for Telegram buttons; it is
separate from its protocol UUID.

3x-ui requests are authorized with `Authorization: Bearer <XUI_API_TOKEN>`.

Include the panel's custom base path in `XUI_BASE_URL`, without `/panel/api`:

```dotenv
XUI_BASE_URL=https://headsgroup.ieshua-god.ru:9000/architecture-page
XUI_INBOUND_ID=1
XUI_SUBSCRIPTION_URL=https://your-subscription-host/sub/:subid
```

Set `XUI_SUBSCRIPTION_URL` to the real subscription service URL. Its host, port,
and base path may differ from the panel. Subscription URLs use the client's
`subId`, and subscription QR codes are sent even when no protocol URL is available.
Client defaults are controlled by the existing `XUI_CLIENT_*` variables.

The API contract is based on the [official 3x-ui OpenAPI specification](https://github.com/MHSanaei/3x-ui/blob/main/frontend/public/openapi.json).

## Verification

```bash
go test ./...
go vet ./...
```

Tests use local HTTP servers; they do not create or delete clients on a live panel.
After configuring `.env`, verify listing, creation, links/QR and removal with a
disposable client on your own panel before using it for regular administration.
