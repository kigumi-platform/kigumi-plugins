# calendar

Shows when things happen, in one calendar: public holidays and business hours from the catalog's `Schedule` entities, and the events of every plugin that provides `calendar-source.v1` ([contract](../../kigumi/spec/capabilities/calendar-source.v1/openapi.yml)), such as maintenance windows, change freezes or notification mutes. Events come in layers, which each person turns on and off.

## Features

- A layer for each schedule `type` in the catalog, such as `holidays`, `business-hours`, `maintenance`, `freeze` or `on-call`, and one for schedules without a type. Schedules come from catalog files or from a calendar feed ([catalog-source-ical](../catalog-source-ical/README.md)).
- The layers of every `calendar-source.v1` provider, named `<plugin>/<id>`, listed under the provider's name (its nav label or manifest `title`) when there is more than one source.
- Each person sees only what they may read: the schedules the catalog lets them read, and the providers `plugin.access` lets them use, each asked as that person.
- Events about one entity, such as the schedules a group owns.
- Admins leave layers out, turn them off by default, or rename and recolor them.
- Each person's choice of layers is kept on the server, so it follows them to another browser.
- A source that is down, slow or still loading does not hold the calendar up: it says which, and that events may be missing.
- Each person's answers from each source are kept for a short while, so reloading or paging back asks no source again; requests that ask the same at once share one call.
- A page with the month, a week with its hours, a timeline, or the coming 30 days as a list, in the browser's time zone; weeks start on the locale's first day. Keys: `t` today, `j`/`k` next and previous, `m`, `w`, `l` and `a` the views, `+`/`-` zoom a timeline in and out. The address keeps the view and date, and a timeline's scale and rows, so it can be shared.
- A timeline, with a row for each layer, each owner (a team) or each entity, and its events as bars across the days, so what overlaps shows at a glance: a release freeze against maintenance windows and holidays, or which teams are frozen when. Overlapping events in a row stack; each row reads as a list for keyboards and screen readers; its Scale (Quarters, Months, Weeks, Days, the default, or Hours) sets how wide a day is, and zooming steps through them (the − and + buttons, `+`/`-`, Ctrl or ⌘ and the wheel, or a pinch, at the pointer), and scrolls sideways without end, loading the days around what is in view, its row names kept in view, opening at now. A bar is as long as its event, at least wide enough to click, so zooming in is how a short one's title gets room; its title stays in it, cut short, whole in its tooltip and details, and Entity rows name each schedule beside its bars.
- A Calendar tab on groups and schedules, or the entities the admin chooses, with the events about the entity: a group's schedules and the events sources say are about it.
- It provides `calendar-source.v1` itself, with its schedule layers, so other plugins that read calendar sources get the schedules too.

## Quick start

```yaml
plugins:
  - name: catalog
    run: ./kigumi-plugins/catalog/bin/catalog
    trustRoot: true
  - name: calendar
    run: ./kigumi-plugins/calendar/bin/calendar
    config:
      layers:
        calendar/business-hours:
          default: off
```

## Configuration

| Key | Default | Description |
|---|---|---|
| `cacheTTL` | `30s` | How long each person's answers from each source are kept, from `0s`, keeping nothing, to `5m`. A source may ask for less with `Cache-Control` |
| `entityTab` | groups and schedules | The entities that get the Calendar tab, with the events about them |
| `entityTab.match` | `{kinds: [group, schedule]}` | an entity selector (kigumi's docs/catalog-entities.md, "Entity selectors"), including `not`, a list of matches of entities to leave out, such as `[{types: [library]}]` (needs a catalog that applies `not`; an older one gets no tab). A `filter` (CEL) is refused here: an older catalog would ignore it and show the tab on every entity the other fields select |
| `layers` | `{}` | Settings of layers, by name, `<plugin>/<id>`: `calendar/holidays` for the catalog's schedules of type `holidays`, `calendar/other` for those without a type, `<plugin>/<id>` for a provider's |
| `layers.*.disabled` | `false` | Leave the layer out for everyone |
| `layers.*.default` | the provider's, else `on` | `on` or `off`: whether the layer shows for someone who has not chosen. Providers may ship a layer off, such as notifications' mutes and routes |
| `layers.*.title` | the provider's | The name to show, at most 64 characters |
| `layers.*.color` | the provider's | One of `blue`, `green`, `red`, `orange`, `yellow`, `purple`, `teal` and `gray`, drawn in the page's theme |

## Schedules

The plugin's own layers are named `<this plugin>/<type>`. A schedule's events are its periods and the occurrences of its recurrences, with their titles, and the times its intervals match each day, joined where they touch. All-day periods are dates in the schedule's zone, the end not included; other times have their offset. A schedule the catalog finds wrong is left out; the catalog's Problems page says why.

A schedule's events carry its owner (its `ownedBy` relation), so a timeline can show a row for each team; a provider's events carry theirs as calendar-source.v1's optional `owner`.

With `entity`, a schedule's events show for the schedule itself and for every entity it relates to, such as the group that owns it.

## Calendar sources

To add events, provide `calendar-source.v1`: answer `GET /_kigumi/cap/calendar-source.v1/events?from=&to=&entity=` with your layers and the events in the range, as the user calls it. The calendar asks every provider at once, for 10 seconds at most, and checks what each answers: a layer or event the contract does not allow is left out and logged, a link off this site dropped. A failed answer is kept for 5 seconds at most, so a source that is down is not asked by every page, and shows again soon after it is back.

The plugin is a provider too: it answers `calendar-source.v1` with its schedule layers for any plugin, with `Cache-Control: max-age=30`, and answers its own page with the same in-process. Core lets a plugin provide a many-provider capability and use the others; it never lists the plugin to itself, and refuses a provider that calls the capability while answering it.

## Pages

The page is at the plugin's mount, in the menu. The tab and the page share their scripts under `/assets/`, which core serves without a user (`public`) so the catalog's sandboxed frames can load them. The tab brings its own styles and time grid, so it runs in a frame, never in the catalog's kit mode, and draws into its own shadow root, so it runs natively too.

## API

The plugin's pages call its API under `/api/calendar` ([openapi.yml](openapi.yml)): `GET events?from=&to=&entity=`, with every layer and whether it shows for the caller, and `GET`/`PUT prefs`, the caller's choices. Choices are kept in `prefs.json` in the data directory, by identity; guests and service accounts keep none.

## Metrics

The plugin serves its metrics to core (`telemetry.metrics` in its manifest), which adds them to `/_kigumi/metrics` with `plugin="calendar"`, and [the SDK's metrics](../sdk/README.md#the-sdks-metrics) too.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `calendar_source_requests_total` | counter | `source`, `result` (`ok`, `error`) | Asks of a calendar source for its events when the cache had no answer; `source` is the provider, or `calendar` for this plugin's own Schedules |
| `calendar_source_request_duration_seconds` | histogram | `source` | How long a calendar source takes to answer |
| `calendar_source_items_dropped_total` | counter | `source` | Layers and events a source answered that calendar-source.v1 does not allow, left out |
| `calendar_cache_lookups_total` | counter | `result` (`hit`, `shared`, `miss`, `bypass`) | Lookups of a source's answer for a person and range: `shared` waited for the same ask in flight, `bypass` asked without keeping, the cache being full. A failed answer is kept 5 seconds too |

## Development

```sh
make build
make test
```
