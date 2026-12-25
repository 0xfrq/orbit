FROM golang:1.27-alpine AS build
WORKDIR /src
COPY main.go ./
RUN CGO_ENABLED=0 go build -o /out/server main.go
FROM alpine:3.20
COPY --from=build /out/server /server
EXPOSE 8080
ENTRYPOINT ["/server"]
