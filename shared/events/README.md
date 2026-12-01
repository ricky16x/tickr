# Shared Event Contracts

All asynchronous domain events published to Kafka or RabbitMQ must wrap their domain payload inside the standard envelope defined in [envelope.schema.json](envelope.schema.json) and [events.proto](../proto/common/v1/events.proto).
