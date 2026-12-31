### Added

- **Command line:** press Tab to complete commands, flags, plugins and entities in bash, zsh, fish and PowerShell 7. `kigumi completion` prints the script, and [the guide](../docs/cli.md#complete-commands-with-tab) says where it goes.

### Changed

- **Command line:** `kigumi plugin` with a wrong name shows the help of the plugin commands only, and `kigumi workflow run --help` works.

### Fixed

- **Command line:** flags work after names too, as in `kigumi plugin status catalog --json`.
