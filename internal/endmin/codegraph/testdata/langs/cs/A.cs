namespace Demo.Cs
{
    public class Widget
    {
        public static Widget Create()
        {
            return new Widget();
        }

        public int Render()
        {
            this.Paint();
            return Util.Format("a");
        }

        public int Paint()
        {
            return 1;
        }

        [Fact]
        public void ChecksRender()
        {
            Render();
        }
    }

    public static class Util
    {
        public static int Format(string value)
        {
            return value.Length;
        }
    }
}
