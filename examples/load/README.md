# The load test

`make load` measures how kigumi does when many people use it. It makes up a company, starts kigumi with its plugins and a PostgreSQL, uses it as people would, and says which goals it met.

Use it before a release, after a change that could slow kigumi down, or to see what your own machine can carry.

## Run it

You need Linux, Go, and `podman` or `docker`. In the repository's root:

```sh
make load                                   # 1,000 entities, about 5 minutes
make load LOAD_ARGS="-entities 10000"
make load LOAD_ARGS="-entities 10000 -replicas 2"
make load LOAD_ARGS="-entities 50000 -people 200 -phases people,change"
```

It works in a folder and a container of its own and removes both when it ends, so it can't touch another kigumi on the machine. Close what else is busy: it would be measured too. Before you compare two runs, also check:

- **CPU:** set the machine to performance mode. On a laptop, connect the charger too: on battery, the CPU can run at half its speed.
- **Disk:** wait a few minutes between long runs. Some disks get slower after minutes of constant writing, and kigumi waits for the disk when it records what people do.

CI runs a small one, with 1,000 entities and two replicas, for every change.

It exits with 1 when a goal was missed, and with 2 when it couldn't finish.

## What it measures

| Phase | What happens |
|---|---|
| Start | kigumi starts, reads the whole catalog, and works out how each entity does on a scorecard, until when the software it runs is supported, and which security problems to fix first. Always measured |
| `people` | 50, 200, then 500 people open lists, search, and read entity pages, docs, scorecards, security problems and what is out of support. Each reads for 1 to 3 seconds between two pages. The first page of each is measured apart: kigumi then works out what they can see |
| `change` | One entity changes, then up to 1,000 at once, while 200 people work |
| `live` | 1,000 open pages wait for live updates, and hear of 20 |
| `events` | A plugin publishes 100, 500 and 900 events a second, then 5,000 at once |
| `memory` | The catalog changes six times. Memory has to stop growing |

One person in ten is an admin, who sees everything. The others see what their team owns, as [`permission-rbac`](../../permission-rbac/README.md)'s starter policies have it.

The same size always gives the same company, so you can compare two runs.

## Options

Pass them in `LOAD_ARGS`:

| Option | Default | What it does |
|---|---|---|
| `-entities` | `1000` | How many entities the company has, about |
| `-people` | `50,200,500` | How many people use it at once, one measurement for each |
| `-for` | `20s` | How long each number of people uses it |
| `-replicas` | `1` | How many replicas of kigumi share the work, behind a load balancer. They share the CPUs too, so this shows that they agree, not that they are faster |
| `-live` | `1000` | Open pages that wait for live updates |
| `-rounds` | `6` | Changes in the `memory` phase |
| `-phases` | all | What to measure, such as `people,change` |
| `-out` | | Also writes the results to this file, as JSON |
| `-leave-free` | `2048` | Stops when the machine has fewer MB of memory left |
| `-keep` | | Keeps the folder with the company, the settings and kigumi's log |

## Read the results

Times are in milliseconds. "95 of 100" is the time within which 95 of 100 requests were answered.

"CPUs busy" says where the time went: `catalog 1.50` means the catalog plugin kept one and a half CPUs busy. A number close to all the CPUs kigumi had means the machine was the limit.

The test runs on the same machine as kigumi. With four CPUs or more, kigumi and PostgreSQL get the first half and the test the other, so they don't slow each other down. There is no network between them, which real people do have.
