# Party Line

Party Line is a shared household landline in the browser. A call rings a home, not a person,
and anyone who is home can pick up.

It is an entry for Kiroween 2026, in the Resurrection category.

## Features

- Each home has a 5-digit number and one shared house key. There are no personal accounts.
- Dialing a home rings everyone who is there, and any of them can answer.
- Several housemates can share one call, like an old party line.
- A second caller gets a busy signal while the line is in use.
- An answering machine plays the home's greeting and records voicemail.
- A phone book of saved contacts, shared by everyone in the home.
- Home settings to rename the home or change its house key.

## Quick start

You need Docker. From a fresh checkout:

```sh
docker compose up --build
```

Open <http://localhost:5173>. Local compose creates two demo homes:

| Home number | House key   |
| ----------- | ----------- |
| `10000`     | `13A4-B82F` |
| `10001`     | `C0FF-EE42` |

To call one from the other, log in to each home in a browser that doesn't share cookies with
the other (for example a normal window and a private window), then dial the other home's number.

To call between two computers on the same network, see
[Calling between two computers](docs/development.md#calling-between-two-computers).

## Docs

- [Features](docs/features.md): what each screen and device does, and the feature flow.
- [Development](docs/development.md): local setup, two computers, hot reload, make targets,
  environment variables, and tests.
- [Deployment](docs/deployment.md): deploying to Render with LiveKit Cloud, and known limits.
- [Architecture](docs/architecture.md): code layout and how the pieces fit together.

## Built with Kiro

The spec for this project (requirements, design, and tasks) is in [`/.kiro`](.kiro). It is
committed on purpose so you can see how the project was planned and built.

## License

[MIT](LICENSE)
