# End of life

Find out what runs without security fixes, and move teams off it before it becomes urgent. The [end-of-life plugin](../end-of-life/README.md#quick-start) has to run.

## 1. Find out what runs

The plugin needs to know which images are live, and what is inside them. [Turn on SBOMs](sboms.md) shows how to get there.

Then open **End of life** and look at two tabs:

- **By software** has each version, the most urgent first, with the teams that run it.
- **Not known** has what couldn't be looked at, and why. Work on this first. A service in this list isn't fine. Nobody knows.

## 2. Set your own dates

The public date isn't always yours. You may pay for longer support, or want everyone to move earlier. Say so once for the whole company:

```yaml
apiVersion: endoflife.kigumi/v1
kind: SoftwareSupport
metadata: {name: php, namespace: kigumi-system}
spec:
  owner: platform
  software: php
  versions:
    - version: "7.4"
      supportedUntil: 2027-06-30
      reason: We pay for security fixes until then.
      replacedBy: "8.4"
```

It counts everywhere: on pages, in notifications and in scorecards. **Allowed longer** on the End of life page lists what your company supports for longer than the vendor, so these don't get forgotten.

Your pull request's CI can check it before it is merged. It then also tells how many services would change:

```sh
kigumi catalog validate --server https://kigumi.example.com software-support.yaml
```

[Your company's own dates](../end-of-life/README.md#your-companys-own-dates) has every field. It covers your own frameworks too, which have no public dates.

## 3. Rank services

A scorecard turns days into a rank that everyone understands:

| Rank | Means |
|---|---|
| S, A, B | Supported, with more or less time left |
| C | Something ends within three months |
| F | Something is out of support |

Copy [the example](../end-of-life/examples/scorecard.yaml), change the days and names, and let the catalog read it. [Scorecards](scorecards.md) shows how to bring one in without a surprise.

## 4. Let teams know in time

Teams get a notification 180, 90 and 30 days before a version they run ends, and when it has ended. They get at most one a day for each, with every version it is about. When you turn the plugin on, that is one summary for each team.

If you want to look around first, start without notifications:

```yaml
- name: end-of-life
  config:
    notify: {days: [], ended: false}
```

Remove the line when your own dates are in. [Notifications](../end-of-life/README.md#notifications) has the details.

## 5. Follow it

- **Over time** on the End of life page shows whether the number goes down.
- **The calendar's layer End of support** helps to plan a migration.
- **Download CSV** gives you a list for a report.
- **The command line** answers in a script:

    ```sh
    kigumi end-of-life list --state ended --owner shop
    ```

## Plan a migration

Say Node.js 20 ends in four months.

1. On **By software**, open Node.js 20. You see the services and teams.
2. If four months are too short, add a `SoftwareSupport` with the day you agreed on, and a `link` to the migration guide. The link shows on every service it is about.
3. Set a [goal](scorecards.md#3-bring-it-in) on the scorecard with the same day. Owners who aren't there yet hear about it.
4. When a team deploys an image with the new version, its service leaves the list within seconds.
