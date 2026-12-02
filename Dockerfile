# Local build only: docker build -t classload .
FROM golang:1.23 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/classload ./cmd/classload && mkdir /out/work

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/classload /classload
COPY --from=build --chown=nonroot:nonroot /out/work /work
USER nonroot
WORKDIR /work
ENV CLASSLOAD_HOME=/work/.classload
ENTRYPOINT ["/classload"]
