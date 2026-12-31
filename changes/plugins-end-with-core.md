### Fixed

- **Core:** plugins stop when core is killed or runs out of memory. Before, they stayed, kept their records locked, and kigumi could not start again. [What happens when core is killed](../docs/operations/failures.md#core-is-killed) has the details.
