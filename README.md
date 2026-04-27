# wpress-extract

A Go library for extracting `.wpress` backup archives created by [All-in-One WP Migration](https://wordpress.org/plugins/all-in-one-wp-migration/).

Supports v1 and v2 archive formats. No dependencies beyond the Go standard library.

## Install

```bash
go get github.com/dolefulowl/wpress-extract
```

## Usage

```go
import wpress "github.com/dolefulowl/wpress-extract"

a, err := wpress.Open("backup.wpress")
if err != nil {
    log.Fatal(err)
}
defer a.Close()

warnings, err := a.Extract("./output", func(pct float64) {
    fmt.Printf("\r%.0f%%", pct)
})
if err != nil {
    log.Fatal(err)
}
for _, w := range warnings {
    log.Println("warning:", w)
}
```

## API

```go
func Open(path string) (*Archive, error)
func (a *Archive) Close() error
func (a *Archive) IsV2() bool
func (a *Archive) Extract(destDir string, progress func(float64)) (warnings []error, err error)
```

`Extract` returns hard errors (I/O failures) separately from soft warnings (CRC mismatches in v2 archives), so you can decide how to handle each.

## License

MIT