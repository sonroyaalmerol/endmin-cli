struct Engine {
    speed: u8,
}

impl Engine {
    fn start(&self) -> u8 {
        run_engine()
    }
}

fn main() {
    let engine = Engine { speed: 3 };
    let speed = engine.start();
    run_engine();
    let _ = speed;
}
