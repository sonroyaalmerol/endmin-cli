struct Engine {
    speed: u8,
}

impl Engine {
    fn new() -> Engine {
        Engine { speed: 1 }
    }

    fn start(&self) -> u8 {
        self.run()
    }

    fn run(&self) -> u8 {
        helper()
    }
}

fn helper() -> u8 {
    1
}

fn main() {
    let engine = Engine::new();
    let speed = engine.start();
    let other = Engine::new().start();
    let _ = (speed, other);
}

#[test]
fn checks_run() {
    helper();
}
