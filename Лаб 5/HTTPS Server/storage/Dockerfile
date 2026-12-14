FROM golang:1.23-alpine AS build
WORKDIR /src
COPY . .
RUN go mod tidy && CGO_ENABLED=0 go build -o /storage .

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /storage /storage
EXPOSE 8080
ENTRYPOINT ["/storage"]
