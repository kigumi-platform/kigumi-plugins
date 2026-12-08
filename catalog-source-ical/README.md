# catalog-source-ical

Loads calendars into the kigumi [catalog](../catalog/README.md) as `Schedule` entities: public holidays, company closures, maintenance windows, change freezes. Each calendar is an iCalendar ([RFC 5545](https://www.rfc-editor.org/rfc/rfc5545)) feed over HTTPS, or a CalDAV ([RFC 4791](https://www.rfc-editor.org/rfc/rfc4791)) calendar, and its events become the schedule's `periods`. Notification policies can then mute during them, and the calendar shows them.

kigumi ships no holiday data. Use a public feed for your country, your company's shared calendar, or write `periods` by hand in your catalog files.

## Features

- Any iCalendar feed: Google Calendar, Outlook and Microsoft 365 published calendars, iCloud, Nextcloud, Fastmail, or a file on a web server. `webcal://` links work.
- CalDAV calendars, such as Nextcloud, Radicale, Baïkal, SOGo, Fastmail or iCloud, signed in with a password or a bearer token.
- Recurring events expand to each time they happen: daily, weekly, monthly or yearly rules, extra dates and exceptions, and a single time that is moved or cancelled.
- All-day events become dates in the schedule's time zone. Timed events keep their own zone, also across summer time.
- Fetches on an interval, sending `If-None-Match` and `If-Modified-Since` so an unchanged feed is not downloaded again. A failed fetch keeps the last copy and shows a problem.
- The last copy of each feed is kept in the data directory, so after a restart the catalog has every schedule before the feeds answer.
- A feed's address, password or token never shows in logs, problems or the catalog.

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

Each feed is a `Schedule` named by `name`; refer to it as `schedule:jp-holidays`, or `schedule:ops/ops-maintenance`. Fetch errors and events that cannot be read show on the catalog's Problems page.

## Configuration

| Key | Default | Description |
|---|---|---|
| `feeds` | `[]` | The calendars, each a `Schedule` entity. Up to 100; for more, run the plugin again under another name |
| `feeds[].name` | required | The entity's name, such as `jp-holidays` |
| `feeds[].namespace` | `default` | Its namespace |
| `feeds[].owner` | required | The group, or `user:<name>`, responsible for it |
| `feeds[].type` | none | The Schedule's `type`, such as `holidays`, `business-hours`, `maintenance`, `freeze` or `on-call`; the calendar groups schedules by it |
| `feeds[].timezone` | required | The IANA time zone, such as `Asia/Tokyo`, of its all-day events and of times written without a zone |
| `feeds[].title` | the calendar's name | The name to show; the feed's own (`X-WR-CALNAME`) when unset |
| `feeds[].description` | the calendar's description | What it is; the feed's own (`X-WR-CALDESC`) when unset |
| `feeds[].url` | | The feed's address: `https://…`, or `webcal://…` as calendar apps link feeds. `http://` only to this host |
| `feeds[].urlFile` | | A file holding the address, for one that is secret, such as a calendar's private address. Read at each fetch |
| `feeds[].caldav` | | A CalDAV calendar, instead of a feed. Set exactly one of `url`, `urlFile` and `caldav` |
| `feeds[].caldav.url` | required | The calendar collection's address, such as `https://dav.example.com/calendars/ops/maintenance/` |
| `feeds[].caldav.username` | none | The user to sign in as, with `passwordFile` |
| `feeds[].caldav.passwordFile` | none | A file holding the password. Read at each fetch |
| `feeds[].caldav.tokenFile` | none | A file holding a bearer token, instead of `username` and `passwordFile`. Read at each fetch |
| `interval` | `1h` | How often to fetch each feed, from `5m` to `24h`. After a failure it tries again sooner: after a minute, then two, four and so on, up to `interval` |
| `daysBack` | `30` | How many days before today a feed's events are kept |
| `daysAhead` | `400` | How many days after today a feed's events are kept. `daysBack` and `daysAhead` together are at most 731 |

A `Schedule` holds at most 2000 periods. A feed with more events in its window keeps the earliest and shows a problem: make the window smaller. A recurring event that happens more than 100000 times in the window, such as every minute, is cut short with a problem.

## How events become periods

- An all-day event is its dates, the last one included: `DTSTART;VALUE=DATE:20270503` to `DTEND;VALUE=DATE:20270506` is `start: 2027-05-03, end: 2027-05-05`.
- A timed event is its times with their offset, such as `2027-01-15T09:00:00-05:00`. A time without a zone is in `timezone`. An event without an end and with no duration is an instant, and left out.
- A recurring event is one period for each time it happens in the window. `EXDATE` times are left out, and an event with the same `UID` and a `RECURRENCE-ID` replaces that one time, or removes it when cancelled.
- Cancelled events (`STATUS:CANCELLED`) are left out. Free/busy (`TRANSP`) is ignored: public holiday feeds mark their events free.
- The event's `SUMMARY` is the period's title.
- The window moves with today, so periods that have ended drop out and new ones appear.

## Time zones

An event's `TZID` is read the way Python's icalendar and Mozilla's calendar code read it:

1. An IANA name, such as `Asia/Tokyo`.
2. A Windows time zone ID or display name, as Exchange and Outlook write them, such as `Tokyo Standard Time` or `(UTC+09:00) Osaka, Sapporo, Tokyo`, by the [CLDR](https://cldr.unicode.org/) table.
3. An IANA name after a prefix, such as `/mozilla.org/20050126_1/Europe/Berlin`.
4. The feed's own `VTIMEZONE` for it, which RFC 5545 requires for every `TZID`: its `X-LIC-LOCATION` when that is an IANA name, else its rules, summer time included.

Abbreviations such as `JST` are not guessed, as many name several zones (`IST`, `CST`): a feed that writes `TZID:JST` defines it in its `VTIMEZONE`, and that is used. An event whose zone none of these finds is left out with a problem.

To update the Windows table, change `cldrRelease` in `windowszones_gen.go` and run `go generate`.

## Precedence

Every `Schedule` it lists has the catalog-source.v1 precedence `synced` and the annotation `kigumi/managed-by: ical`. A `Schedule` of the same name in your own catalog files wins, quietly; to change one, change the calendar.

## Credentials

Keep secrets out of `kigumi.yml`: put a private feed address in a file for `urlFile`, and a CalDAV password or token in a file for `passwordFile` or `tokenFile`. Each file holds one line and is read at each fetch, so rotating it needs no restart. Make the files readable only by the user running kigumi.

## Availability

Until every feed has been fetched once, or has a copy from an earlier run, the plugin answers `503` and the catalog says it is not complete, so nothing takes a missing holiday as no holiday. A feed that fails on its very first fetch, with no copy, shows a problem and no schedule.

## Development

```sh
make build
make test
```
