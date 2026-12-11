<div align="center">

<img src="./docs/design-mockup/icon-master.svg" width="88" height="88" alt="LZSync" />

# LZSync

**One beatmap library across every osu! client on your machine.**

[![Release](https://img.shields.io/github/v/release/ShineBreaker/LZSync?label=Release&color=7C6CF0)](https://github.com/ShineBreaker/LZSync/releases)
[![Build](https://img.shields.io/github/actions/workflow/status/ShineBreaker/LZSync/release.yml?label=Build)](https://github.com/ShineBreaker/LZSync/actions/workflows/release.yml)
[![Platform](https://img.shields.io/badge/Platform-Windows%20%7C%20macOS%20%7C%20Linux-2E3540)](https://github.com/ShineBreaker/LZSync/releases)
[![Go](https://img.shields.io/github/go-mod/go-version/ShineBreaker/LZSync?color=00ADD8)](./go.mod)
[![License: MIT](https://img.shields.io/badge/License-MIT-3DDC97.svg)](./LICENSE)
[![Listed on Awesome MyGo](https://awesomemygo.dev/badge.svg)](https://awesomemygo.dev/apps/lzsync)

**English** | [简体中文](./README.zh-CN.md)

</div>

---

## Stop importing the same beatmaps five times

Running official osu!lazer alongside DeltaLazer, Ez2Lazer, g0v0, and classic osu!stable splits your beatmaps and settings across separate folders. Importing a 30 GB song folder into five clients eats 150 GB of disk space. Copying `client.realm` by hand strips custom fork columns, mixes private server IDs with Bancho IDs, or triggers a database reset when schema versions differ.

LZSync connects the osu! clients on your machine to a single local hub. Download a beatmap, build a collection, or change your key bindings in one client, click **Sync**, and play in every other client without keeping a separate copy of every file.

## Why players use LZSync

- **Five clients, one disk footprint.** LZSync stores every audio track, background image, `.osu` chart, skin element, and `.osr` replay once in a SHA-256 content-addressed store. Files are tied to that store by links — a symlink first, a hardlink where the volume allows, a copy only when neither is possible or you choose the copy policy — when a client that both pulls and writes is collected, and when osu!stable is written to. A lazer client that is only written to receives plain copies from the store, and a pull-only client keeps its own files untouched. Clients that both pull and write, together with osu!stable, therefore normally share the disk space of one.
- **Sync across lazer forks and osu!stable.** Move beatmap sets, collections, skins, ruleset settings, and shared `game.ini` options both ways between Realm-based lazer clients and classic osu!stable's `Songs/`, `Skins/`, `collection.db`, and `osu!.<user>.cfg` files in the same run. Only settings that map losslessly are carried to and from stable.
- **Eight data categories.** Sync beatmap sets with all difficulties, collections, user skins, local scores with replays, key bindings, ruleset settings, mod presets, and shared `game.ini` options. Toggle each category on or off on the home screen.
- **Three-way change tracking.** LZSync remembers what each client had at the end of the last sync. A regular run also brings write targets that are missing an item up to a state the decision rules can judge. If you add maps to a collection or rebind a key in one client, that update propagates to the others. If two clients change the same item in different ways, LZSync pauses that item and lets you choose which client wins or keep both versions separate.
- **Deletions stay deleted.** Removing a beatmap inside a client records a per-client deletion marker. Future syncs will not bring deleted beatmaps back unless you restore them from the Deleted view.
- **Client-aware translation.** LZSync adapts records for each target client before writing. It keeps Ez2Lazer's 7 custom columns intact, keeps Bancho beatmap ids for g0v0 leaderboards and isolates g0v0 score and account ids from Bancho, warns before DeltaLazer gimmick charts go to editors that drop gimmick sections, and filters out unsupported rulesets or mods.
- **Built-in database protection.** LZSync never alters a client's `client.realm` schema version and never writes to `osu!.db`. Before every write, it verifies that the game is closed, saves a timestamped database backup that you can restore in two clicks, and checks the database structure before committing.

## Supported clients

LZSync works with four osu!lazer forks — official **osu!lazer**, **DeltaLazer**, **Ez2Lazer**, and **g0v0** — plus classic **osu!stable**, five clients in total.

| Client | Synced categories | Storage format | Client-specific handling |
|---|---|---|---|
| **osu!lazer** | All 8 categories | `client.realm` v52 | Official Bancho baseline |
| **DeltaLazer** | All 8 categories | `client.realm` v51 | Detects gimmick chart sections and filters editor key ranges |
| **Ez2Lazer** | All 8 categories | `client_52012.realm` v52012 | Preserves 7 custom columns, attaches `EzRatingData` to new difficulties, and skips BMS or external sets on export |
| **g0v0** | All 8 categories | `client.realm` v52 | Keeps Bancho beatmap ids so private-server leaderboards still load, isolates g0v0 score and account ids, skips market rulesets, and syncs only the first 12 global key actions (its numbering diverges from lazer's) |
| **osu!stable** | Beatmap sets, collections, skins, ruleset settings, and `game.ini` options (mapped to `osu!.<user>.cfg`) | `osu!.db`, `collection.db`, `Songs/`, `Skins/`, `osu!.<user>.cfg` | Links song and skin folders where possible (copy fallback), rewrites `collection.db` via temp-file rename, and only carries settings that round-trip losslessly; never touches `osu!.db` |

## How a sync run works

1. **Connect your clients once.** Launch LZSync to scan default data folders on Windows, macOS, and Linux, or drag any client folder into the window. Each client connects to the hub through a **Pull** track on top and a **Write** track on the bottom.
2. **Click Sync.** LZSync reads changes from your enabled clients, lists targets that are missing items in a fill-in summary, displays exact item counts on each client's write track, and switches the main button to **Write N items**. Click a second time to write.
3. **Decide only when needed.** Unambiguous additions and edits flow on their own. When two clients edit the same setting or a beatmap has a newer version, a card appears under **Pending** so you can pick a client's version, update to the new beatmap version, or click **Keep difference**.
4. **Browse your unified library.** Open Beatmap Sets, Collections, Skins, or Scores in the sidebar to search across every client at once. Colored dots on each row show which clients have the item, which will receive it on the next sync, and where conflicts exist.

## Screenshots

**Sync console.** Every connected client on one screen: each client pulls from and writes to a single local hub, with per-category switches and one Sync button.

![LZSync sync console](docs/screenshots/sync-console.png)

**Settings.** Language, baseline client, data directory and backup paths, engine and link support status, the game process guard that holds writes while a client is still running, plus advanced options and the log viewer.

![LZSync settings](docs/screenshots/settings.png)

## Download

Get the latest prebuilt release for your platform on the [GitHub Releases](https://github.com/ShineBreaker/LZSync/releases) page:

| Platform | Packages | Notes |
|---|---|---|
| **Windows x64** | `LZSync Setup *.exe`, portable `.zip` | Includes required runtime libraries |
| **macOS Universal** | `.dmg` for Apple Silicon and Intel | Ad-hoc signed; right-click and choose Open on first launch |
| **Linux x86_64** | `.deb`, `.rpm`, `.AppImage`, `.tar.gz` + `install.sh` | Requires GTK 4.14 or later (no WebKitGTK) |

LZSync includes full English and Simplified Chinese interfaces. The interface starts in Simplified Chinese on first launch, and you can switch languages at any time in **Settings** (the choice applies until the app restarts).

## Technical documentation

Architecture details, sync decision rules, database safety invariants, and source build instructions live in separate docs:

- [Technical & build guide](./docs/technical.md)
- [Product behavior model & system design](./docs/design.md)
- [UI & interaction specification](./docs/ui-spec.md)
- [Native `librealm-ffi` build guide](./docs/dev-native.md)
- [Architecture Decision Records](./docs/adr/)
- [Client fork research notes](./docs/research/)

## License

[MIT](./LICENSE)
