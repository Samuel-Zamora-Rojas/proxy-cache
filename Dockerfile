FROM golang:1.22-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -o /out/proxy ./cmd/proxy \
 && CGO_ENABLED=0 go build -o /out/loadgen ./cmd/loadgen

FROM alpine:3.20 AS proxy
COPY --from=build /out/proxy /proxy
EXPOSE 8080 9090
ENTRYPOINT ["/proxy"]

FROM alpine:3.20 AS loadgen
COPY --from=build /out/loadgen /loadgen
ENTRYPOINT ["/loadgen"]
