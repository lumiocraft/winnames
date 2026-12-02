# Third-party code

classload is original code except for three libraries, all permissively licensed and linked into the binary:

| Library | Use | License |
| --- | --- | --- |
| gopkg.in/yaml.v3 | reading test files | MIT (parts Apache-2.0) |
| github.com/coder/websocket | WebSocket client and mock server | ISC |
| github.com/HdrHistogram/hdrhistogram-go | latency histograms | MIT |

Adding a dependency needs a line here first (name, use, license).
