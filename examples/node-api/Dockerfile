FROM node:24-alpine
WORKDIR /app
COPY package.json server.js ./
EXPOSE 8080
USER node
CMD ["node", "server.js"]
