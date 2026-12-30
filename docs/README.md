# Clank documentation

[SPEC.md](../SPEC.md) describes the language as it works today, and `clank spec` prints it. `clank doc search <name>` finds library functions with their types, and `clank <command> --help` describes the tools. These files add detail on single subjects:

| Document | Subject |
|----------|---------|
| [packages.md](packages.md) | Packages: commands, versions, `clank.pkg` and `clank.lock` |
| [affine-types.md](affine-types.md) | Design of affine types. Its examples use an older syntax; SPEC.md section 3.5 has the current one |
| [refinement-types.md](refinement-types.md) | Design of refinement types. Its examples use an older syntax; SPEC.md section 3.4 has the current one |

[archive/](archive/README.md) holds the design documents from before and during the first implementation. They are kept as history. Don't learn the language from them.
