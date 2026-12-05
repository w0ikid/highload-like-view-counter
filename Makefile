.PHONY: run test build up migrate seed
run:
	go run -tags swagger ./cmd/http
test:
	go test ./...
	go test -tags swagger ./...
build:
	go build ./...
up:
	docker compose up --build -d
migrate:
	go run ./cmd/migrate up
seed:
	go run ./cmd/seed -posts 100

.PHONY: k8s-image k8s-load
k8s-image:
	docker build -t highload-counters:sis4 . && kind load docker-image highload-counters:sis4 --name counters
k8s-load:
	python3 benchmarks/sis4/run.py $(NAME) --peak $(or $(PEAK),1500) --chaos $(or $(CHAOS),none)
