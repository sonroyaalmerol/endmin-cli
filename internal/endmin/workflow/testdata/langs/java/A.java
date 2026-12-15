package demo.app;

import org.junit.Test;

public class App {
    public static App create() {
        return new App();
    }

    public void run() {
        this.helper();
        helper();
        App.create();
    }

    private void helper() {
    }

    @Test
    public void checksRun() {
        run();
    }
}
