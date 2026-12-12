webui-css:
	cd internal/webui && npx @tailwindcss/cli -i ./styles/input.css -o ./static/app.css --minify

webui-flow:
	cd internal/webui && npm ci && npm run flow
