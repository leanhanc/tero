## MODIFIED Requirements

### Requirement: Backup
`sudo tero backup` SHALL write one file, encrypted to the recovery key, holding every app's settings (name, display name, repository, branch, folder, deploy on push, run together and the pinned repository id), every variable with its value, scope and seal, and each approved source. It SHALL NOT hold the login, sessions, passkeys, the security log, the GitHub connection, deploy history or copies of released values. It SHALL never replace an existing file, SHALL give the file to the admin who ran it with mode 0600, and SHALL list any variable it left out because the master key that sealed it was lost. It SHALL be available only as a root command.

#### Scenario: Backup made
- **WHEN** the admin runs `sudo tero backup --output <file>`
- **THEN** the file is theirs with mode 0600, holds no value or repository in the clear, and the command says how many apps it holds and that it opens only with the recovery key

#### Scenario: Existing file kept
- **WHEN** the file named by `--output` already exists
- **THEN** the command fails and the file is unchanged

#### Scenario: No rollback after restore
- **WHEN** a backup is restored onto a new server
- **THEN** no app offers rollback until it has deployed there
