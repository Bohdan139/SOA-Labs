FROM golang:1.23-alpine AS build
WORKDIR /src
COPY . .
RUN go mod tidy && CGO_ENABLED=0 go build -o /catalog .

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /catalog /catalog
EXPOSE 8080
ENTRYPOINT ["/catalog"]
