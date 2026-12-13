# Licensing

Dagu is licensed under the GNU General Public License version 3 or later (`GPL-3.0-or-later`), except for the files listed in [MIT-licensed files](#mit-licensed-files). See [LICENSE](./LICENSE).

"The Dagu Authors" in copyright notices means everyone who has contributed to Dagu, as recorded in its git history.

Anyone may run, study, modify, and distribute Dagu under those terms, including for commercial purposes such as selling copies or services. The [Licensing FAQ](https://docs.dagu.sh/overview/licensing-faq) covers common cases: running Dagu internally, delivering it to customers, and embedding it in a product.

## Embedded Go API

The Go package `github.com/dagucloud/dagu/v2` exposes an experimental embedded API. A program that imports it forms a combined work with Dagu, and distributing that program means licensing the whole work under the GPL (GPLv3 section 5). Running the `dagu` CLI or server as a separate program does not extend the GPL to your workflows or to the programs Dagu starts.

## MIT-licensed files

These files are under the MIT License, so code generated from them or copied out of them can be used under any license:

- `api/v1/api.yaml`: the OpenAPI specification of the REST API.
- `schemas/`: the JSON Schemas for DAG, configuration, and workflow test files. See [schemas/LICENSE](./schemas/LICENSE).
- `examples/`: the example workflows and programs. See [examples/LICENSE](./examples/LICENSE).

The programs in `examples/embedded/` import the embedded Go API, so a program built from them is still a combined work under the GPL, as described above.

## Dependencies

Third-party libraries linked into Dagu binaries must be available under a license compatible with `GPL-3.0-or-later`. The release build accepts the licenses that existing dependencies use, permissive licenses such as BSD, MIT, or Apache-2.0 and file-level copyleft licenses such as MPL-2.0, and fails on any other license until it is reviewed and added to the lists in `scripts/notices/generate.sh` and `desktop/packaging/notices/about.toml`. The spreadsheet engine `github.com/xuri/excelize/v2` (BSD-3-Clause) follows this rule, as do the PDF reader `github.com/klippa-app/go-pdfium` (MIT), which carries PDFium (BSD-3-Clause) as WebAssembly, and the WebAssembly runtime `github.com/tetratelabs/wazero` (Apache-2.0). The npm packages that the embedded web UI is built from follow the same rule; its font, Hanken Grotesk, is under the SIL Open Font License 1.1, which lets the font be bundled with any software.

The menu icons of Dagu Desktop in `desktop/src-tauri/icons/menu/` are drawn from Lucide 0.525.0 (https://lucide.dev, ISC). Its license is in that folder's `LICENSE`.
