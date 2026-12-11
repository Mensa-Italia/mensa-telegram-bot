# syntax=docker/dockerfile:1
# The admin panel's image. Built from admin-panel/ ONLY: it cannot see, and does not need,
# a single file of the bot.
FROM golang:1.26-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags='-s -w' -o /out/admin-panel .

FROM gcr.io/distroless/static-debian12:nonroot
ENV HTTP_ADDR=:8081
COPY --from=build /out/admin-panel /admin-panel
EXPOSE 8081
USER nonroot:nonroot
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
	CMD ["/admin-panel", "-healthcheck"]
ENTRYPOINT ["/admin-panel"]
