# Run from examples/kafka.
.PHONY: demo up down test test-integration

demo: up            ## start Redpanda, produce, consume
	cd .. && go run ./kafka

up:
	docker compose up -d --wait

down:
	docker compose down -v

test:               ## no broker needed
	cd .. && go test -race ./kafka

test-integration: up
	cd .. && go test -race -tags integration -count=1 -timeout 120s ./kafka
