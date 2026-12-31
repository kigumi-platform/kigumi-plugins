### Added

- **notifications:** change a silence with **Edit**: when it ends, why, and what it mutes. `PUT /silences/{id}` does the same.
- **notifications:** **Silence again** makes a new silence from a past one.
- **notifications:** a silence can start later, and start and end at an exact time.

### Changed

- **notifications:** past silences are under **Past silences**, a page at a time, below those in force. In the API, `state`, `limit` and `offset` choose which to list.
- **ui-shell:** a picker shows the namespace of a chosen entity outside `default`, such as `Dev (payments/dev)`, so two with the same name can be told apart.
- **notifications:** the notice about a silence does the same, and Deliveries and Silences show the full name, such as `group:payments/dev`, under each group and person.
