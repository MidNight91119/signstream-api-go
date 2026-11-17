# SignStream API (Go). Static binary, no cgo: the SQLite driver is pure Go.
#   docker build -t signstream-api .
#   docker run -p 8787:8787 -v signstream-data:/data --env-file .env signstream-api
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /signstream-api ./cmd/api

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /signstream-api /signstream-api
COPY dictionary.json /dictionary.json
ENV PORT=8787 DATABASE_URL=/data/signstream.sqlite DICTIONARY_PATH=/dictionary.json
EXPOSE 8787
VOLUME /data
USER nonroot
ENTRYPOINT ["/signstream-api"]
