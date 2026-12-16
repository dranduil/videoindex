FROM golang:1.26-trixie AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
COPY examples ./examples
RUN --mount=type=cache,target=/root/.cache/go-build go test -trimpath ./... && go build -trimpath -o /usr/local/bin/vindex .

FROM python:3.12-slim-trixie AS runtime
ENV PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1 HF_HUB_OFFLINE=1 OMP_NUM_THREADS=1 OPENBLAS_NUM_THREADS=1 TOKENIZERS_PARALLELISM=false MPLCONFIGDIR=/tmp/matplotlib HOME=/tmp
WORKDIR /app
RUN apt-get update && apt-get install -y --no-install-recommends ffmpeg libgl1 libportaudio2 ca-certificates && rm -rf /var/lib/apt/lists/*
COPY requirements.txt .
RUN pip install --no-cache-dir --only-binary=:all: -r requirements.txt
RUN apt-get update && apt-get install -y --no-install-recommends libegl1 libgles2 && rm -rf /var/lib/apt/lists/*
FROM runtime
COPY --from=build /usr/local/bin/vindex /usr/local/bin/vindex
COPY worker ./worker
COPY tools ./tools
COPY examples ./examples
RUN mkdir data media models && chown 1000:1000 data media models
USER 1000:1000
ENTRYPOINT ["vindex"]
CMD ["serve"]
