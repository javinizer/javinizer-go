# Migration Guide: PowerShell to Go

Guide for migrating from the original PowerShell Javinizer to Javinizer Go.

## Key Differences

| Feature | PowerShell | Go | Notes |
|---------|-----------|-----|-------|
| Config Format | JSON | YAML | Manual (see Step 2) |
| Actress Data | CSV (jvThumbs.csv) | SQLite Database | See Step 4 |
| Genre Mapping | CSV (jvGenres.csv) | SQLite Database | See Step 3 |
| Platforms | Windows-focused | Linux, macOS, Windows | See [installation options](../README.md#installation) |
| Runtime | PowerShell modules | Prebuilt CLI | Optional browser and media tools depend on your settings |

## Compatibility Notes

- NFO output is compatible with Kodi/Plex workflows.
- Javinizer Go can be run alongside PowerShell Javinizer during migration.
- Database/storage formats are different, so PowerShell and Go databases are not directly interchangeable.

## Migration Steps

### 1. Install Javinizer Go

```bash
# Download binary or build from source
javinizer init
```

`javinizer init` creates a default configuration file and initializes the SQLite database. The config path defaults to `configs/config.yaml`; override it with `--config <path>`.

### 2. Convert Configuration

The PowerShell version used `jvSettings.json`. Javinizer Go uses YAML.

**PowerShell (jvSettings.json):**
```json
{
  "sort.metadata.priority.actress": ["r18dev", "dmm"],
  "sort.metadata.priority.title": ["r18dev", "dmm"]
}
```

**Go (config.yaml):**
```yaml
config_version: 3
scrapers:
  dmm:
    enabled: true
metadata:
  priority:
    actress:
      - r18dev
      - dmm
    title:
      - r18dev
      - dmm
```

> **Note:** This example enables DMM and restricts `actress` and `title` to the two named scrapers. By default, only `r18dev` is enabled. Empty or omitted field lists inherit `scrapers.priority`. See [Metadata priority](./02-configuration.md#metadata-priority).

> **Config versioning:** Keep `config_version: 3` when you edit the generated file. Javinizer treats an unversioned YAML file as v0. On startup, it backs up older Go configs (v0, v1, or v2) and replaces them with defaults. **It does not preserve custom settings.** Run `javinizer config migrate --dry-run` before starting Javinizer with an older file. This command does not convert PowerShell JSON.

### 3. Migrate Genre Replacements

**PowerShell (jvGenres.csv):**
```csv
Original,Replacement
Blow,Blowjob
Creampie,Cream Pie
```

**Recommended: bulk import from JSON**

`javinizer genre import <input.json>` loads many replacements at once. The expected format is a JSON array of objects with `original` and `replacement` fields:

```json
[
  { "original": "Blow", "replacement": "Blowjob" },
  { "original": "Creampie", "replacement": "Cream Pie" }
]
```

Convert your CSV to this JSON, then import:

```bash
# Convert jvGenres.csv → genres.json (requires Python 3)
python3 -c "
import csv, json
with open('jvGenres.csv', newline='') as f:
    rows = list(csv.DictReader(f))
json.dump([{'original': r['Original'], 'replacement': r['Replacement']} for r in rows],
          open('genres.json', 'w'), indent=2)
"

# Import into the database
javinizer genre import genres.json
```

The import deduplicates: entries whose `original` already exists with the same `replacement` are skipped; all others are upserted. On completion it prints `Imported: N, Skipped: N, Errors: N`.

**Alternative: add entries one at a time**

```bash
javinizer genre add "Blow" "Blowjob"
javinizer genre add "Creampie" "Cream Pie"
```

**Back up or transfer replacements:**

```bash
javinizer genre export replacements-backup.json   # write to a file
javinizer genre export                             # print to stdout
javinizer genre list                               # show a table
```

### 4. Migrate Actress Data

PowerShell stored actress thumbnails in `jvThumbs.csv`. Go stores actress records — name, Japanese name, thumbnail URL, aliases, and DMM ID — in a SQLite table and manages them through the `actress` command.

**Bulk import from JSON** (`javinizer actress import <input.json>`). The expected format is a JSON array of objects with these fields:

```json
[
  {
    "first_name": "Momo",
    "last_name": "Sakura",
    "japanese_name": "桜空もも",
    "thumb_url": "https://example.com/momo.jpg",
    "aliases": "もも|Sakura Momo",
    "dmm_id": 12345
  }
]
```

| Field | Description |
|-------|-------------|
| `first_name` / `last_name` | Romanized name parts |
| `japanese_name` | Japanese name used in identity matching |
| `thumb_url` | Thumbnail image URL |
| `aliases` | Pipe-separated alternate-name metadata; not trusted resolver mappings |
| `dmm_id` | DMM actress ID (optional; `0` if unknown) |

```bash
javinizer actress import actresses.json
```

For a portable catalog, omit `id` or set it to zero. A nonzero `id` refers to a local database row, not a DMM ID. Keep a verified DMM ID in `dmm_id`.

Each row commits separately. Check `Errors` and `Conflicted` even when the command exits successfully. If you import the same JSON twice without changing the records, the second import reports them as `Unchanged` and `Skipped`. Check the [actress import rules](03-cli-reference.md#actress) before enabling name overwrites.

The inline `aliases` field (for example, `Stage A|Stage B`) is stored metadata only. Importing it does not create trusted `actress_aliases` mappings, participate in identity matching or candidate quarantine, or move movie credits. Curated `actress_aliases` mappings are separate resolver evidence and must be managed deliberately. The field is preserved in actress records and exports; not every UI displays it.

When converting legacy CSV data to this JSON format, keep alternate names in the inline field only as metadata. Importing a CSV-derived list does not curate or validate resolver aliases.

**Back up, transfer, or merge actresses:**

```bash
javinizer actress export actresses-backup.json     # back up to a file
javinizer actress export                            # print to stdout
javinizer actress list
javinizer actress merge --target 12 --source 34 --dry-run
```

Replace `12` and `34` with the local IDs you checked. The preview shows how the fields would merge. Applying the merge deletes the source record, so back up the database before removing `--dry-run`.

## Workflow Comparison

### PowerShell Workflow

```powershell
# Import module
Import-Module Javinizer

# Set location
Set-JavinizerLocation -Input "C:\Videos"

# Run
Javinizer -Path "C:\Videos"
```

### Go Workflow

```bash
# Initialize (once)
javinizer init

# Preview the plan for a copy of your files
javinizer sort ~/Videos/Test --dry-run
```

## Tips for Migration

1. **Keep PowerShell version**: Run both in parallel during migration
2. **Test on copies**: Don't process your main library immediately
3. **Compare results**: Scrape same IDs in both versions
4. **Dry run first**: Always use `--dry-run` in Go version
5. **Backup data**: Keep CSV files as backup reference

---

**Next**: [Development Guide](./09-development.md)
