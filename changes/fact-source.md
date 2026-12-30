### Added

- **Contracts:** `fact-source.v1` lets a plugin offer facts about entities, such as when a service was last deployed, for scorecards to use. See [its guide](../docs/plugins/providing.md#facts-about-entities).
- **Contracts:** `scorecard.v1` answers the company's scorecards with their levels and checks, how an entity does on each, and when that changed.
- **Contracts:** `scorecard.v1` answers what an entity needs for the next level.
- **Contracts:** `scorecard.v1` tells of changed results with the event `scorecard.result.changed.v1`, which can also leave kigumi.
- **Command line:** `kigumi scorecard show` lists an entity's levels, and `kigumi scorecard explain` tells why its checks fail. See [the command line](../docs/cli.md#look-at-scorecards).
- **Contracts:** `catalog.v1` lists every entity of some kinds in short, with its title, its owner and what it is inside, for pages that count and group them.
- **Contracts:** a badge can have a named colour, such as gold, for a level. See [the badge fields](../docs/plugins/badges.md).
- **Contracts:** a plugin can answer 503 when asked for its entity tabs and cards in `catalog-entity-ui.v1`, until it can work them out. The catalog keeps the ones it has.
