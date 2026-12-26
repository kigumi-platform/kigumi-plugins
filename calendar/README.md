# calendar

Shows when things happen, in one calendar: holidays, business hours, maintenance windows, change freezes and on-call shifts.

Events come from two places:

- **`Schedule` entities** in the catalog, from files or from a [calendar feed](../catalog-source-ical/README.md).
- **Other plugins** that provide calendar events, such as notification mutes.

| You want to | Read |
|---|---|
| Add the calendar | [Quick start](#quick-start) |
| Find your way around the page | [Use the calendar](#use-the-calendar) |
| Hide, rename or recolor a layer | [Layers](#layers) |
| Show your plugin's events | [Add events from a plugin](#add-events-from-a-plugin) |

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
          default: "off"      # there for whoever turns it on
```

**Calendar** is now in the menu. To put something in it, add a [`Schedule`](../../kigumi/docs/catalog-entities.md#schedule) to the catalog.

## Use the calendar

| View | Key | Shows |
|---|---|---|
| Month | `m` | The month. |
| Week | `w` | The week, with its hours. It starts on the first day of your locale. |
| Timeline | `l` | A row for each layer, owner or entity, with events as bars. |
| Agenda | `a` | The coming 30 days, as a list. |

- **Keys:** `t` is today, and `j` and `k` are next and previous.
- **Times** are in your browser's time zone.
- **To share what you see,** copy the address. It keeps the view, the date, and a timeline's scale and rows.
- **Your choice of layers** is kept on the server, so you have it in every browser. Guests and service accounts can't save one.

**You see only what you may read:** the schedules the catalog lets you read, and the plugins you may use.

**If a source is down or slow,** the calendar shows the rest. It names the source, and that events may be missing.

### The timeline

Use it to see what overlaps, such as a freeze and a maintenance window, or which teams are frozen when.

- **Zoom** with **Scale** (Quarters to Hours), `+` and `-`, Ctrl or ⌘ and the wheel, or a pinch.
- **Scroll sideways** as far as you like. It loads the days as you go.
- **A short event** still has a bar wide enough to click. Its whole title is in the tooltip and the details.
- **With a keyboard or screen reader,** each row reads as a list.

### The Calendar tab

Groups and schedules have a **Calendar** tab with the events about them. For a group, that is its schedules, and the events other plugins say are about it. Choose other entities with `entityTab.match`.

## Layers

A layer is a set of events you can turn on and off. Its name is `<plugin>/<id>`:

| Layer | Has |
|---|---|
| `calendar/<type>`, such as `calendar/holidays` | The catalog's schedules of that type. |
| `calendar/other` | Schedules without a type. |
| `<plugin>/<id>` | Another plugin's events. |

If you give this plugin another name, its layers have that name instead of `calendar`.

**A schedule** shows its periods, the days its recurrences fall on, and the hours its intervals match. It also shows on the calendar of every entity it relates to, such as its owner. One with a mistake is left out, and the catalog's **Problems** page shows why.

To change a layer for everyone, use [`layers`](#configuration). People can still turn layers on and off, except one you disable.

## Configuration

| Key | Default | Description |
|---|---|---|
| `cacheTTL` | `30s` | How long each person's answers from a source are kept, `0s` (not at all) to `5m`. A source can ask for less with `Cache-Control`. |
| `entityTab` | | The [Calendar tab](#the-calendar-tab). |
| `entityTab.match` | `{kinds: [group, schedule]}` | The entities that get it: an [entity selector](../../kigumi/docs/catalog-entities.md#entity-selectors), without `filter`. |
| `layers` | `{}` | Settings for [layers](#layers), by name. |
| `layers.*.disabled` | `false` | `true` leaves the layer out for everyone. |
| `layers.*.default` | the plugin's, else `on` | `on` or `off`, for people who haven't chosen. |
| `layers.*.title` | the plugin's | The name to show, up to 64 characters. |
| `layers.*.color` | the plugin's | `blue`, `green`, `red`, `orange`, `yellow`, `purple`, `teal` or `gray`. |

An old catalog that doesn't support `not` in a selector shows no tab when `entityTab.match` uses it. `filter` is refused, because an old catalog would ignore it and show the tab on too many entities.

## Add events from a plugin

Provide [`calendar-source.v1`](../../kigumi/spec/capabilities/calendar-source.v1/openapi.yml): one endpoint that answers your layers, and your events in a range of dates. It is called as the person looking, so answer only what they may see.

- **Answer within 10 seconds.** A source that fails is asked again after 5 seconds.
- **What the contract doesn't allow** is left out and logged. A link to another site is dropped.
- **Give events an `owner`,** and a timeline can show them by team.

This plugin provides `calendar-source.v1` too, with the catalog's schedules, so other plugins can read them.

## API and data

The page uses the API at `/api/calendar` ([openapi.yml](openapi.yml)): `GET events`, and `GET` or `PUT prefs` for your choice of layers.

Choices are kept in the plugin's [database](../../kigumi/docs/configuration/database.md). While it's down, the calendar shows an error to signed-in people, so that nobody's choices are lost.

Scripts under `/assets/` are served without signing in, because the catalog shows the tab in a sandboxed frame. They hold no data.

## Metrics

kigumi adds these to `/_kigumi/metrics` with `plugin="calendar"`, together with [the SDK's metrics](../sdk/README.md#the-sdks-metrics).

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `calendar_source_requests_total` | counter | `source`, `result` (`ok`, `error`) | Requests to a calendar source that the cache couldn't answer. `source` is the provider, or `calendar` for this plugin's own schedules |
| `calendar_source_request_duration_seconds` | histogram | `source` | How long a calendar source takes to answer |
| `calendar_source_items_dropped_total` | counter | `source` | Layers and events left out because the contract doesn't allow them |
| `calendar_cache_lookups_total` | counter | `result` (`hit`, `shared`, `miss`, `bypass`) | Lookups in the cache. `shared` waited for the same request already on its way. `bypass` wasn't kept, because the cache was full |

## Development

```sh
make build
make test
```
