# calendar

Shows when things happen, in one calendar: public holidays and business hours from the catalog's `Schedule` entities, and the events of every plugin that provides `calendar-source.v1` ([contract](../../kigumi/spec/capabilities/calendar-source.v1/openapi.yml)), such as maintenance windows, change freezes or notification mutes. Events come in layers, which each person turns on and off.

## Features

- A layer for each schedule `type` in the catalog, such as `holidays`, `business-hours`, `maintenance`, `freeze` or `on-call`, and one for schedules without a type. Schedules come from catalog files or from a calendar feed ([catalog-source-ical](../catalog-source-ical/README.md)).
- The layers of every `calendar-source.v1` provider, named `<plugin>/<id>`.
- Each person sees only what they may read: the schedules the catalog lets them read, and the providers `plugin.access` lets them use, each asked as that person.
- Events about one entity, such as the schedules a group owns.
- Admins leave layers out, turn them off by default, or rename and recolor them.
- Each person's choice of layers is kept on the server, so it follows them to another browser.
- A source that is down, slow or still loading does not hold the calendar up: it says which, and that events may be missing.
- Each person's answers from each source are kept for a short while, so reloading or paging back asks no source again; requests that ask the same at once share one call.
- It provides `calendar-source.v1` itself, with its schedule layers, so other plugins that read calendar sources get the schedules too.

## Quick start

```yaml
plugins:
  - name: catalog
    run: ./kigumi-plugins/catalog/bin/catalog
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
| `layers` | `{}` | Settings of layers, by name, `<plugin>/<id>`: `calendar/holidays` for the catalog's schedules of type `holidays`, `calendar/other` for those without a type, `<plugin>/<id>` for a provider's |
| `layers.*.disabled` | `false` | Leave the layer out for everyone |
| `layers.*.default` | `on` | `on` or `off`: whether the layer shows for someone who has not chosen |
| `layers.*.title` | the provider's | The name to show, at most 64 characters |
| `layers.*.color` | the provider's | One of `blue`, `green`, `red`, `orange`, `yellow`, `purple`, `teal` and `gray`, drawn in the page's theme |

## Schedules

The plugin's own layers are named `<this plugin>/<type>`. A schedule's events are its periods, with their titles, and the times its intervals match each day, joined where they touch. All-day periods are dates in the schedule's zone, the end not included; other times have their offset. A schedule the catalog finds wrong is left out; the catalog's Problems page says why.

With `entity`, a schedule's events show for the schedule itself and for every entity it relates to, such as the group that owns it.

## Calendar sources

To add events, provide `calendar-source.v1`: answer `GET /_kigumi/cap/calendar-source.v1/events?from=&to=&entity=` with your layers and the events in the range, as the user calls it. The calendar asks every provider at once, for 10 seconds at most, and checks what each answers: a layer or event the contract does not allow is left out and logged, a link off this site dropped. A failed answer is kept for 5 seconds at most, so a source that is down is not asked by every page, and shows again soon after it is back.

The plugin is a provider too: it answers `calendar-source.v1` with its schedule layers for any plugin, with `Cache-Control: max-age=30`, and answers its own page with the same in-process. Core lets a plugin provide a many-provider capability and use the others; it never lists the plugin to itself, and refuses a provider that calls the capability while answering it.

## API

The plugin's pages call its API under `/api/calendar` ([openapi.yml](openapi.yml)): `GET events?from=&to=&entity=`, with every layer and whether it shows for the caller, and `GET`/`PUT prefs`, the caller's choices. Choices are kept in `prefs.json` in the data directory, by identity; guests and service accounts keep none.

## Development

```sh
make build
make test
```
