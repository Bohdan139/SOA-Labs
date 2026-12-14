FROM golang:1.23-alpine AS build
WORKDIR /src
COPY . .
RUN go mod tidy && CGO_ENABLED=0 go build -o /iam .

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /iam /iam
EXPOSE 8080
ENTRYPOINT ["/iam"]
