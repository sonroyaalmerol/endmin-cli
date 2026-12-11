webui-css:
	cd internal/webui && npx @tailwindcss/cli -i ./styles/input.css -o ./static/app.css --minify
