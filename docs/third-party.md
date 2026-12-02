# Third-party Go modules

Every module classload depends on, with its license. All are free open source
with permissive licenses; there is no copyleft in the tree.

| Module | Version | License | Used for |
| --- | --- | --- | --- |
| github.com/HdrHistogram/hdrhistogram-go | v1.4.0 | BSD-2-Clause | latency histograms |
| gopkg.in/yaml.v3 | v3.0.1 | MIT and Apache-2.0 | test file parsing |
| google.golang.org/grpc | v1.67.3 | Apache-2.0 | gRPC transport |
| google.golang.org/protobuf | v1.35.2 | BSD-3-Clause | dynamic protobuf messages, reflection descriptors |
| google.golang.org/genproto/googleapis/rpc | v0.0.0-20240814 | Apache-2.0 | gRPC status details (indirect) |
| golang.org/x/net | v0.28.0 | BSD-3-Clause | HTTP/2 framing for gRPC (indirect) |
| golang.org/x/sys | v0.28.0 | BSD-3-Clause | system calls (indirect) |
| golang.org/x/text | v0.17.0 | BSD-3-Clause | text encoding (indirect) |

License texts ship in each module's source under the Go module cache and in
the vendored copies of release builds. `gopkg.in/yaml.v3` carries both
notices because it combines an MIT license with the Apache-2.0 notice file.
