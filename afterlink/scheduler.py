import argparse
import os
import time
from datetime import datetime
from pathlib import Path

from .adapters import db
from .adapters.batches import Batches
from .ports import StorageError


def main() -> None:
    parser = argparse.ArgumentParser(description="Проверить срок автоматической постановки партии")
    parser.add_argument("--at", type=datetime.fromisoformat, help="Время ISO 8601 с часовым поясом")
    args = parser.parse_args()
    root = Path(os.environ.get("HABR_DATA_DIR", "data/habr_web"))
    if args.at is not None and args.at.tzinfo is None:
        parser.error("Укажите часовой пояс, например 2026-01-01T10:00:00Z")
    now = args.at.timestamp() if args.at else time.time()
    try:
        db.initialize(root, create=False)
        run = Batches(root).tick(now)
    except StorageError as exc:
        raise SystemExit(str(exc)) from exc
    print(run.message + (f": партия №{run.batch_id}" if run.batch_id else ""))


if __name__ == "__main__":
    main()
