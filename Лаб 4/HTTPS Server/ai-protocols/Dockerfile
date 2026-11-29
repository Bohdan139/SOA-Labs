FROM golang:1.22-alpine AS build
WORKDIR /src
COPY go.mod go.sum* ./
COPY . .
RUN go mod download && \
    go build -o /out/function-calling ./cmd/function-calling && \
    go build -o /out/mcp-server ./cmd/mcp-server && \
    go build -o /out/a2a-agent ./cmd/a2a-agent

FROM alpine:3.20
WORKDIR /app
COPY --from=build /out/function-calling /usr/local/bin/function-calling
COPY --from=build /out/mcp-server /usr/local/bin/mcp-server
COPY --from=build /out/a2a-agent /usr/local/bin/a2a-agent
