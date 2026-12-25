# catalog-source-ical

Loads calendars into the kigumi [catalog](../catalog/README.md) as [`Schedule`](../catalog/docs/kinds.md#schedule) entities: public holidays, company closures, maintenance windows, change freezes. The calendar plugin shows them, and notification policies can mute during them.

A calendar is an iCalendar feed over HTTPS ([RFC 5545](https://www.rfc-editor.org/rfc/rfc5545)), or a CalDAV calendar ([RFC 4791](https://www.rfc-editor.org/rfc/rfc4791)).

kigumi ships no holiday data. Use a public feed for your country, your company's shared calendar, or write `periods` by hand in your catalog files.

## Features

- **Any iCalendar feed:** Google Calendar, Outlook and Microsoft 365 published calendars, iCloud, Nextcloud, Fastmail, or a file on a web server. `webcal://` links work.
- **CalDAV calendars:** Nextcloud, Radicale, Baïkal, SOGo, Fastmail or iCloud, with a password or a bearer token.
- **Recurring events,** with extra dates, exceptions, and single times that are moved or cancelled.
- **Time zones:** timed events keep their own, also across summer time.
- **Light on the feed:** an unchanged one isn't downloaded again.
- **Keeps working:** a failed fetch keeps the last copy and shows a problem. The copies are in the data directory, so schedules are there right after a restart.
- **Private:** a feed's address, password or token never shows in logs, problems or the catalog.

## Quick start

```yaml
plugins:
  - name: catalog
    run: ./kigumi-plugins/catalog/bin/catalog
    trustRoot: true
  - name: catalog-source-ical
    run: ./kigumi-plugins/catalog-source-ical/bin/catalog-source-ical
    config:
      feeds:
        - name: jp-holidays
          owner: platform
          type: holidays
          timezone: Asia/Tokyo
          url: https://calendar.example.com/holidays/jp.ics
        - name: ops-maintenance
          namespace: ops
          owner: ops
          type: maintenance
          timezone: Europe/Stockholm
          caldav:
            url: https://dav.example.com/calendars/ops/maintenance/
            username: svc-kigumi
            passwordFile: /etc/kigumi/secrets/caldav-password
```

Each feed becomes a `Schedule`. Refer to these two as `schedule:jp-holidays` and `schedule:ops/ops-maintenance`. Fetch errors and events that can't be read show on the catalog's Problems page.

## Configuration

| Key | Default | Description |
|---|---|---|
| `feeds` | `[]` | The calendars, each a `Schedule` entity. Up to 100; for more, run the plugin again under another name |
| `feeds[].name` | required | The entity's name, such as `jp-holidays` |
| `feeds[].namespace` | `default` | Its namespace |
| `feeds[].owner` | required | The group, or `user:<name>`, responsible for it |
| `feeds[].type` | none | The Schedule's `type`, such as `holidays`, `business-hours`, `maintenance`, `freeze` or `on-call`. The calendar groups schedules by it |
| `feeds[].timezone` | required | The IANA time zone, such as `Asia/Tokyo`, of its all-day events and of times written without a zone |
| `feeds[].title` | the calendar's name | The name to show. Unset, the feed's own (`X-WR-CALNAME`) |
| `feeds[].description` | the calendar's description | What it is. Unset, the feed's own (`X-WR-CALDESC`) |
| `feeds[].url` | | The feed's address: `https://…`, or `webcal://…` as calendar apps link feeds. `http://` only to this host |
| `feeds[].urlFile` | | A file holding the address, for one that is secret, such as a calendar's private address. Read at each fetch |
| `feeds[].caldav` | | A CalDAV calendar, instead of a feed. Set exactly one of `url`, `urlFile` and `caldav` |
| `feeds[].caldav.url` | required | The calendar collection's address, such as `https://dav.example.com/calendars/ops/maintenance/` |
| `feeds[].caldav.username` | none | The user to sign in as, with `passwordFile` |
| `feeds[].caldav.passwordFile` | none | A file holding the password. Read at each fetch |
| `feeds[].caldav.tokenFile` | none | A file holding a bearer token, instead of `username` and `passwordFile`. Read at each fetch |
| `interval` | `1h` | How often to fetch each feed, from `5m` to `24h`. After a failure it tries again after a minute, then two, four and so on, up to `interval` |
| `daysBack` | `30` | How many days before today a feed's events are kept |
| `daysAhead` | `400` | How many days after today a feed's events are kept. `daysBack` and `daysAhead` together are at most 731 |

### Limits

- A `Schedule` holds at most 2000 periods. A feed with more events in its window keeps the earliest and shows a problem. Make the window smaller.
- A recurring event that happens more than 100,000 times in the window, such as every minute, is cut short with a problem.

## How events become periods

| Event | Period |
|---|---|
| All-day, from `20270503` to `20270506` | `start: 2027-05-03, end: 2027-05-05`. A feed's end is the day after the last one. |
| Timed | Its times with their offset, such as `2027-01-15T09:00:00-05:00`. Without a zone, they are in `timezone`. |
| Timed, without an end or a duration | None: it is over at once. |
| Recurring | One for each time it happens in the window. |
| Cancelled (`STATUS:CANCELLED`) | None. |

- The event's `SUMMARY` is the period's title.
- `EXDATE` times are left out. An event with the same `UID` and a `RECURRENCE-ID` replaces that one time, or removes it when cancelled.
- Free or busy (`TRANSP`) is ignored, since public holiday feeds mark their events as free.
- The window moves with today. Periods that have ended drop out, and new ones appear.

## Time zones

An event's `TZID` is looked up in this order, as Python's icalendar and Mozilla's calendar code do:

1. An IANA name, such as `Asia/Tokyo`.
2. A Windows time zone ID or display name, as Exchange and Outlook write them, such as `Tokyo Standard Time` or `(UTC+09:00) Osaka, Sapporo, Tokyo`, by the [CLDR](https://cldr.unicode.org/) table.
3. An IANA name after a prefix, such as `/mozilla.org/20050126_1/Europe/Berlin`.
4. The feed's own `VTIMEZONE` for it: its `X-LIC-LOCATION` when that is an IANA name, else its rules, summer time included.

An event whose zone isn't found is left out with a problem.

Abbreviations such as `JST` are never guessed, since some name several zones (`IST`, `CST`). They work when the feed defines them in a `VTIMEZONE`, as RFC 5545 requires.

To update the Windows table, change `cldrRelease` in `windowszones_gen.go` and run `go generate`.

## Precedence

A `Schedule` of the same name in your own catalog files wins, without a problem. To change one that comes from a calendar, change the calendar.

They have the annotation `kigumi/managed-by: ical`, and the precedence `synced` ([the same entity twice](../catalog/docs/reference.md#the-same-entity-twice)).

## Credentials

Keep secrets out of `kigumi.yml`, each in a file of its own:

- a private feed address, in `urlFile`;
- a CalDAV password, in `caldav.passwordFile`, or a token, in `caldav.tokenFile`.

A file holds one line. It is read at each fetch, so you can change the secret without a restart. Make it readable only by the user that runs kigumi.

## Availability

Until every feed has been fetched once, or has a copy from before, the plugin answers `503`. The catalog then isn't [complete](../catalog/docs/reference.md#while-the-catalog-starts), so nothing takes a missing holiday for a normal day.

A feed that fails on its very first fetch, with no copy, shows a problem and no schedule.

## Development

```sh
make build
make test
```
