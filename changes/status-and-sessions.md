### Changed

- **ui-shell:** administrators find other people's sessions on a page of their own, **User sessions** in the user menu. **Signed-in devices** in Settings now shows only your own.
- **ui-shell:** the Status page marks a plugin that works but reports a problem as **Needs attention**. Counts above the table show only the plugins of one status, and plugins with problems come first.

### Fixed

- **catalog:** two groups of kinds with the same colour are no longer reported as a problem on the Status page. There are six colours, so with more groups some have to share.
- **ui-shell:** the count on the bell and other top bar badges is readable in the dark theme. It was white on yellow.
- **workflows:** the **Jump to latest** button in a run's logs is readable in the dark theme.
- **ui-shell:** warnings are the same yellow in both themes, on badges, bars, charts and dots. In the light theme they looked red, like errors. Your own `styles` colour still wins.
