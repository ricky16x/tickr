# Shared Event Contracts

All asynchronous domain events published to Kafka or RabbitMQ must wrap their domain payload inside the standard envelope defined in [envelope.schema.json](file:///home/ricky16x/Desktop/tickr/shared/events/envelope.schema.json) and [events.proto](file:///home/ricky16x/Desktop/tickr/shared/proto/common/v1/events.proto).
