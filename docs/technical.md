# LZSync technical guide

**English** | [简体中文](./technical.zh-CN.md)

This document covers LZSync's storage architecture, sync decision model, client compatibility rules, database safety guards, and build instructions. For the product overview and downloads, see the [main README](../README.md).

## Hub-and-spoke storage model

LZSync does not copy `client.realm` files between clients. Instead, it maintains a local SQLite database named `hub.db` as the single source of truth and a SHA-256 content-addressed directory named `store/` for raw files. Each osu! client acts as a projection target.

```mermaid
flowchart LR
    subgraph Clients["Installed osu! clients"]
        L["osu!lazer v52"]
        D["DeltaLazer v51"]
        E["Ez2Lazer v52012"]
        G["g0v0 v52"]
        S["osu!stable Songs + collection.db"]
    end
    subgraph Hub["LZSync local hub"]
        DB[("hub.db SQLite")]
        Store[("store/ SHA-256 blobs")]
    end
    Clients -- "1. Pull: read metadata + adopt files" --> Hub
    Hub -- "2. Write: place files + batch write" --> Clients
```

**Pull phase.** LZSync reads entities from each source client into `hub.db` on an insert-if-absent basis. The hub never overwrites existing canonical records and stores client-specific values as per-client variants. Raw audio, background, `.osu`, skin, and `.osr` files move into `store/` under their two-level SHA-256 prefix path. For clients that both pull and write, LZSync then links them back at the original game paths — a symlink first, a hardlink when the volume allows, and a byte copy when neither link type is available or the copy policy is set. For pull-only clients, LZSync reads metadata and copies files into the store without modifying the client's directory.

**Write phase.** When writing to a lazer client, LZSync first copies the run's files from `store/` into that client's `files/` directory (a file already there is skipped) and then writes metadata rows in batches. When writing to osu!stable, it places the files under `Songs/` and `Skins/` as links — a symlink first, a hardlink when the volume allows, a copy otherwise. A client that both pulls and writes has the copied files replaced by links to `store/` when it is recollected after the write; a write-only lazer client keeps the copies.

## Baseline three-way decision and global intersection

LZSync separates an item's sync identity from its current value and tracks a per-client baseline from the end of the previous sync run:

- **Beatmap sets** match by online ID on the same server, or by artist, title, and mapper metadata after user confirmation. Their value is the set content hash.
- **Collections** match by name. LZSync evaluates membership per beatmap MD5 hash, so beatmaps added to the same collection in different clients merge without conflict.
- **Skins and scores** are immutable and content-addressed. LZSync fills in missing items across target clients.
- **Key bindings** match by ruleset name, variant, and action integer. Their value is the set of key combinations.
- **Ruleset settings, mod presets, and `game.ini` keys** match by their respective keys and compare as whole values.

On each sync run, LZSync compares each client's current snapshot against its recorded baseline:

1. **Single-source change.** If only one source client changed an item relative to its baseline and the target client has not modified its own copy, LZSync propagates the new value.
2. **Conflict.** If multiple clients changed the same item to different values, or if a newly connected client holds a different value from an existing history, LZSync leaves all clients untouched and surfaces the item in the Pending list. You can pick one client's variant to apply everywhere or click Keep difference to advance all baselines to their current values.
3. **Deletion tracking.** Deleting an item inside a client records a per-client tombstone in `hub.db`. Deletions do not propagate to other clients, and future runs do not re-send deleted items unless you restore them from the Deleted filter in the Library view.
4. **Global intersection.** A sync run exports only data that every enabled target client accepts. LZSync intersects `ActionInt` key binding actions (the same number must name the same action on both sides), `StatisticsJson` hit result keys, and `game.ini` keys across the target set so every target receives a valid record. Columns are not intersected across targets: each target gets the official baseline columns its own database has, and a column it lacks is left unwritten with the omission counted.

## Client compatibility rules

LZSync supports five clients: four osu!lazer forks (official osu!lazer, DeltaLazer, Ez2Lazer, and g0v0) plus classic osu!stable, which stores its data in flat files instead of a Realm database.

Fork-specific behavior is declared as data in `ForkProfile` entries inside `internal/forks`, and the sync core contains no hardcoded client branches. The official upstream column whitelists live in the `internal/deploy` writers, while osu!stable's legacy binary formats and `osu!.<user>.cfg` mapping have dedicated implementations in `internal/legacydb`, `internal/deploy`, and `internal/inisettings`. Each client's profile data:

| Client | Default directory | Storage files | Disk version | Compatibility rules |
|---|---|---|---|---|
| **osu!lazer** | `osu` | `client.realm`, `files/` | `52` | Official upstream baseline on Bancho. |
| **DeltaLazer** | `deltalazer` | `client.realm`, `files/` | `51` | Detects `[BeatmapSectionGimmicks]` and `[BeatmapHitObjectGimmicks]` in `.osu` files and warns before writing to clients whose editors drop gimmick sections on save. Keeps only key bindings whose action number means the same thing on both ends: global actions `0..98`, and ruleset actions without the editor segment. |
| **Ez2Lazer** | `osu-Ez2Lazer` | `client_52012.realm`, `files/` | `52012` | Decodes `52012` as upstream version `52` plus Ez revision `12` (any Ez revision is recognized). Preserves 7 custom columns across `Beatmap`, `Score`, and `BeatmapSet` during in-place updates and attaches the `EzRatingData` embedded record to new difficulty rows. Skips `bms` ruleset data, `ext:set:` external beatmap sets, and scores with non-zero `JudgeMode` or `HealthMode`. |
| **g0v0** | `g0v0` | `client.realm`, `files/` | `52` | Keeps official beatmap `OnlineID`s — g0v0-server stores Bancho beatmap ids, and the client will not load a leaderboard or submit a score when that id is missing. Still isolates `g0v0.top` score and account ids. Skips custom market rulesets where `OnlineID >= 10` and their scores. Global key bindings sync only for the first 12 actions: g0v0's global action numbering diverges from lazer's from action 12 on. |
| **osu!stable** | Custom install path | `osu!.db`, `collection.db`, `Songs/`, `Skins/`, `osu!.<user>.cfg` | Legacy binary | Syncs beatmap sets, collections, skins, ruleset settings, and `game.ini` options that map losslessly to `osu!.<user>.cfg`. Scans `Songs/` directly and reads `osu!.db` for difficulty MD5 and star ratings. Writes `Songs/<setID> <artist> - <title>/` and `Skins/<name>/` folders as links, or as copies where links are unavailable, and rewrites `collection.db` via temp-file rename. Never writes to `osu!.db`; the game indexes new song folders on launch. |

lazer, DeltaLazer, Ez2Lazer, and osu!stable all use Bancho beatmap ids, so syncing them never cleared `Beatmap.OnlineID`. Only g0v0's separate account realm used to. Ez2Lazer's optional `ServerPreset` (`Official` / `Manual` / `g0v0` in `EzSkinSettings.ini`) and g0v0's `CustomApiUrl` are per-install settings, not extra profiles. A later sync repairs charts that were already wiped: a missing beatmap id is filled from another client in the same beatmap namespace, or from an older row in the same database (including a soft-deleted one). A leaderboard status is restored only from that same database, never invented from the official client. Score and account ids are not part of the repair.

LZSync never overwrites client-local fields such as `DateAdded`, `LastPlayed`, `StatusInt`, `StarRating`, `PP`, `Hidden`, and local audio offsets on existing rows. It also excludes credentials and machine-bound files including `Token`, `Username`, `ReleaseStream`, `framework.ini`, `storage.ini`, and `online.db` from sync.

## Database safety guards

Official osu!lazer deletes and recreates `client.realm` if it encounters an unrecognized schema version or structural corruption. LZSync enforces strict guards on every write path:

- **Zero schema migration.** LZSync opens `client.realm` through `realm-core 20.1.1` in dynamic mode, matching file format v24 used by the clients' Realm NuGet packages. It reads the disk schema version and never modifies it. If a client upgrades to a newer Realm file format in the future, LZSync refuses to open the file rather than upgrading its format.
- **Process and session lock detection.** Before writing, LZSync checks for running game processes including `osu!`, `osu!.exe`, `Ez2Lazer`, and `g0v0!`, and verifies exclusive write access through `realm-core` session locks.
- **Automatic backups before every write.** LZSync creates a timestamped copy of `client.realm` or `collection.db` in `backups/` before modifying any target client. You can restore any backup from the client menu on the Sync screen.
- **Batch transactions with DriftGuard.** Writes execute in explicit batches. Before committing each batch, DriftGuard compares before and after snapshots of the database's class and property schema and rolls back the entire batch if any structural change occurred.
- **Atomic configuration and legacy writes.** Modifications to `game.ini` and `collection.db` write to a temporary file, verify readability, and replace the target via atomic rename after backing up the original file.
- **Container export fallback.** You can export any beatmap set, skin, or score as a standard `.osz`, `.osk`, or `.osr` archive without writing to a target database.

## Building from source

LZSync uses a Go backend with `purego` bindings to the `realm-core` C API and a native desktop UI built on [MyGo](https://github.com/egoist/mygo) 1.0 (no web frontend). The build does not require cgo; the MyGo CLI is the `go tool mygo` declared in `go.mod`.

### Prerequisites

- Go 1.27.3 or newer
- GTK 4.14 or later on Linux (no WebKitGTK). The `manifest.scm` file declares the full toolchain for GNU Guix and `direnv`.
- CMake, Ninja, and GCC 13 on Linux, MSVC on Windows, or Xcode Command Line Tools on macOS to build `librealm-ffi`.

### Build and verify

```bash
# 1. Fetch and build the pinned realm-core 20.1.1 C API shared library
./scripts/fetch-librealm.sh

# 2. Run all verification gates: Go build/vet, `mygo vet`, integration tests, and bundle
just gates

# 3. Launch the desktop app
just run
```

To run the UI in demo mode without `librealm-ffi` or installed game directories:

```bash
LZSYNC_MOCK=1 just dev
```

## Further reading

- [Product behavior model and system design](./design.md)
- [UI and interaction specification](./ui-spec.md)
- [Native `librealm-ffi` build notes](./dev-native.md)
- [Architecture Decision Records](./adr/)
- [Client fork research notes](./research/)
- [Domain glossary](../GLOSSARY.md)
