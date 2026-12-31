# Clank packages

How packages are declared, downloaded and locked. SPEC.md has the short version.

## Commands

```bash
clank pkg init [<name>]           # create clank.pkg in current dir
clank pkg add <target>            # add a dep, or change its version
clank pkg install                 # download everything, bring clank.lock up to date
clank pkg update [<name>]         # newest release with the same major version
clank pkg list                    # every package in use (direct + transitive)
clank pkg versions <repo>         # a repository's releases
clank pkg remove <name>           # remove a dep
```

`pkg add` takes one target and works out the rest:

```bash
clank pkg add user/repo                   # newest release this Clank can use, or the default branch if there are none
clank pkg add user/repo@1.2.0             # a release (v1.2.0 is the same)
clank pkg add user/repo@main              # any other tag, a branch, or a full commit hash
clank pkg add https://github.com/user/repo
clank pkg add git@github.com:user/repo.git
clank pkg add ./libs/util                 # local path (..\util and C:\util work on Windows)
clank pkg add user/repo --as other        # import name, when two packages share one
clank pkg add user/repo --dev             # [dev-deps]: importable only from `clank test`
```

It resolves everything the package needs before writing anything, so a
failure leaves `clank.pkg` and `clank.lock` as they were. Edits to `clank.pkg`
keep comments and layout. It then prints the `use` line and the package's
public functions and types.

Only `add`, `install`, `update` and `remove` change `clank.lock`. `run`,
`check`, `eval`, `test` and `list` follow it exactly, download locked packages
that aren't cached, and fail with `E507` when it doesn't cover what
`clank.pkg` asks for. A program that imports no external package needs no
lock file and no network.

- `install --locked` fails instead of changing `clank.lock` (for CI).
- `--offline` with any `pkg` command, or `CLANK_OFFLINE=1` for any command, never downloads.
- `GITHUB_TOKEN` gives access to private repositories. It is sent only to
  github.com, over HTTPS.
- `CLANK_GITHUB_URL` fetches from a mirror of github.com instead. The token is
  not sent to it.

## Versions

A package is identified by its repository, not by its name: `al/util` and
`bob/util` are different packages. Releases are tags of the form `v1.2.3` or
`1.2.3`; other tags, including prereleases, are reachable only with `rev`.

- `version = "1.2.0"` is a minimum: 1.2.0 or any later 1.x. Ranges, `1.2`
  and `^1.2.0` are errors that suggest the full version to write.
- Resolution is minimal version selection. Each repository gets the highest
  minimum that any package in the program asks for, and never anything newer.
- A program contains one version of each repository. When packages need
  different majors, `E501` names both; `rev` in the project's own `clank.pkg`
  settles it for everyone.
- `update` moves the project's own deps to the newest release with the same
  major and writes the new minimum to `clank.pkg`. It reports newer majors
  without moving to them.

## Clank versions

```
name = "strx"
version = "0.1.1"
clank = "0.3.0"
```

`clank` is the Clank version a package was written for. It is one full
version and means "this or later". `pkg init` fills it in.

- **An older Clank refuses the package** with `E509`, which names the package
  and the version it needs. `run`, `check`, `eval`, `test` and `pkg` cover the
  project and the packages it uses; `fmt` and `lint` only look at the project.
- **A newer Clank always accepts it**, silently. Most changes to the language
  don't affect most packages, so there is no way to state an upper limit, and
  one found in a published package is ignored.
- **When a package does break**, the errors in its code come with a note that
  says which Clank it was written for and how to look for a newer release.
  Packages from the same minor version (0.3.1 under 0.3.4) get no note.
- `pkg add user/repo` and `pkg update` choose the newest release that this
  Clank can use, and report a newer one that they had to skip. A version you
  name yourself, or that a package asks for, is never replaced by another. If
  what a dependency needs in turn is too new, `pkg update` leaves that
  dependency where it is, says so, and updates the rest.
- A project can't support an older Clank than its packages do. `pkg add` and
  `pkg update` raise `clank` when a package needs more (`[dev-deps]` don't
  count), and add it when it is missing. `pkg install` only suggests this.
- `pkg list` shows the version each package was written for.

A library that works unchanged on a new Clank needs no new release. Raise
`clank` when the code starts to use something newer. If a new Clank breaks the
library, fix it, set `clank` to that version and tag a new release: users of
the older Clank keep getting the release before it.

Development builds of Clank have no version. They accept every package.

Downloads are cached in `~/.clank/cache/github.com/<owner>/<repo>@<commit>/`
and shared by all projects. The contents are hashed each time they are used
and compared with `clank.lock`; a mismatch is `E504`, and the code is not run.
Archives are unpacked without links, and names that leave the package folder
are refused.

## Importing a package

External imports use the `&` sigil so they're visually distinct from
local file imports. A package is a single flat namespace from the
consumer's perspective — internal subdirectory layout is invisible.

```clank
use &hello-clank                 # all public symbols as hello-clank.X
use &hello-clank as hc           # alias: hc.X
use &hello-clank (greet)         # selective, unqualified
```

Only packages declared in the importing project's (or package's) own
`clank.pkg` can be imported. A package that is present because another one
needs it is an error until it is added.

Names of different packages, or of different files in a project, never clash,
private ones included. That holds for functions, types, constructors, effects
and interfaces. Declarations that are written the same, such as two packages
each declaring `type Pair = Pair(Int, Int)`, are one type; declarations that
differ are different types, even under one name. Only the language's own
`Option`, `Ordering`, their constructors and `raise` cannot be redefined with
another meaning. Importing one name unqualified from two places is an error.

If two files in the same package declare the same `pub` name (function,
type, variant, effect, or op), the `duplicate-pub-name` linter (rule
`W220`) flags it at `pkg install` time — consumers never hit these
collisions at use site.

## Manifest (`clank.pkg`)

The manifest uses a simple key-value format (not JSON, not TOML — minimal syntax):

```
name = "my-app"
version = "0.1.0"
clank = "0.3.0"
entry = "main"
license = "MIT"
repository = "https://github.com/user/my-app"

[deps]
net-http = { github = "user/net-http", version = "1.2.0" }
json-schema = { github = "user/json-schema", rev = "main" }
util as bobs-util = { github = "bob/util" }     # imported as &bobs-util
shared = { path = "../shared" }

[dev-deps]
test-helpers = { github = "user/test-helpers", version = "0.1.0" }
```

A dependency has `github` or `path`. With `github`, `version` (a minimum) or
`rev` (one exact tag, branch or commit) is optional. The left side is the
package's own name; `name as other` imports it as `&other`. `#` starts a
comment outside quotes.

Path deps are read from disk as they are and may have path and GitHub deps of
their own. A package published on GitHub can't have path deps.

## Lock file (`clank.lock`)

The lock file is JSON, written by clank and meant to be committed:

```json
{
  "lock_version": 2,
  "packages": {
    "github.com/user/net-http": {
      "name": "net-http",
      "version": "1.2.3",
      "commit": "a167aef2cf8aa0f4e0712399b261967e383b8958",
      "hash": "sha256:62420abb16c94c85...",
      "deps": { "strx": "github.com/user/strx" }
    }
  }
}
```

Packages are keyed by full address. `version` is present for releases and
`rev` for `rev` deps; `deps` maps the package's own import names to
addresses; `dev: true` marks packages needed only through `[dev-deps]`. Path
deps are not listed. There are no timestamps, so the file changes only when a
package does.

Lock files written by clank 0.x before this format (`lock_version` 1) didn't
record commits. They are never used: `clank pkg install` replaces them.
